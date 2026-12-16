// Command smoke drives the ingestion slice without the gateway: it stores an
// object, creates the document record, starts IngestWorkflow through the Dapr
// workflow HTTP API and runs a search. It expects port-forwards to MongoDB,
// the object store and a Dapr sidecar (see `make smoke`).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"dapr-durable-ai/pkg/blob"
	"dapr-durable-ai/pkg/ids"
	"dapr-durable-ai/pkg/model"
	"dapr-durable-ai/pkg/store"
)

func main() {
	var (
		mongoURI = flag.String("mongo", "mongodb://durable:dev-only-password@127.0.0.1:27017/?directConnection=true&authSource=admin", "MongoDB URI")
		s3       = flag.String("s3", "http://127.0.0.1:9000", "object store endpoint")
		dapr     = flag.String("dapr", "http://127.0.0.1:3500", "Dapr sidecar HTTP endpoint of the ingest app")
		tenant   = flag.String("tenant", "acme", "tenant ID")
		file     = flag.String("file", "", "file to ingest")
		docID    = flag.String("doc", "", "existing document ID to re-ingest (default: new)")
		query    = flag.String("query", "", "search query to run afterwards")
	)
	flag.Parse()
	ctx := context.Background()
	must := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	}

	st, err := store.Connect(ctx, *mongoURI, "durable_ai", "smoke")
	must(err)
	bl, err := blob.New(blob.Config{Endpoint: *s3, Bucket: "documents", AccessKey: "durable-dev", SecretKey: "dev-only-secret-key", PathStyle: true})
	must(err)

	if *file != "" {
		raw, err := os.ReadFile(*file)
		must(err)
		id := *docID
		name := (*file)[strings.LastIndex(*file, "/")+1:]
		if id == "" {
			id = ids.NewDocID()
			now := time.Now().UTC()
			must(st.CreateDocument(ctx, model.Document{ID: id, TenantID: *tenant, OwnerID: "smoke", Filename: name,
				ObjectKey: ids.ObjectKey(*tenant, id, name), Status: model.DocUploaded, CreatedAt: now, UpdatedAt: now}))
		}
		key := ids.ObjectKey(*tenant, id, name)
		must(bl.Put(ctx, key, "", bytes.NewReader(raw)))
		info, err := bl.Head(ctx, key)
		must(err)
		instance := ids.IngestInstance(id, info.ETag)
		in, _ := json.Marshal(model.IngestInput{TenantID: *tenant, DocID: id, ObjectKey: key, ETag: info.ETag, Filename: name})
		start := time.Now()
		code, body := call(http.MethodPost, *dapr+"/v1.0/workflows/dapr/"+model.WorkflowIngest+"/start?instanceID="+instance, in)
		fmt.Printf("doc=%s instance=%s start=%d %s\n", id, instance, code, body)
		if code/100 != 2 {
			must(fmt.Errorf("workflow did not start"))
		}
		for {
			_, body := call(http.MethodGet, *dapr+"/v1.0/workflows/dapr/"+instance, nil)
			var s struct {
				RuntimeStatus string            `json:"runtimeStatus"`
				Properties    map[string]string `json:"properties"`
			}
			_ = json.Unmarshal([]byte(body), &s)
			if s.RuntimeStatus != "RUNNING" && s.RuntimeStatus != "PENDING" && s.RuntimeStatus != "" {
				fmt.Printf("status=%s after %s\n  output=%s\n  failure=%s\n", s.RuntimeStatus, time.Since(start).Round(time.Millisecond),
					s.Properties["dapr.workflow.output"], s.Properties["dapr.workflow.failure.error_message"])
				break
			}
			if time.Since(start) > 5*time.Minute {
				must(fmt.Errorf("timed out; last status: %s", body))
			}
			time.Sleep(500 * time.Millisecond)
		}
		d, err := st.GetDocument(ctx, *tenant, id)
		must(err)
		fmt.Printf("document status=%s chunks=%d error=%q\n", d.Status, d.ChunkCount, d.Error)
	}

	if *query != "" {
		req, _ := json.Marshal(model.SearchRequest{TenantID: *tenant, Query: *query, TopN: 3})
		code, body := call(http.MethodPost, *dapr+"/v1.0/invoke/"+model.AppKnowledge+"/method/search", req)
		var res model.SearchResponse
		_ = json.Unmarshal([]byte(body), &res)
		fmt.Printf("search http=%d hits=%d reranked=%v\n", code, len(res.Hits), res.Reranked)
		for _, h := range res.Hits {
			t := strings.ReplaceAll(h.Text, "\n", " ")
			if len(t) > 110 {
				t = t[:110]
			}
			fmt.Printf("  %.3f %s %v | %s\n", h.Score, h.ChunkID, h.Metadata["heading"], t)
		}
		if code != 200 {
			fmt.Println(body)
		}
	}
}

func call(method, url string, body []byte) (int, string) {
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}
