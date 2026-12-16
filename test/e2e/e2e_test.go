//go:build e2e

// Package e2e drives the deployed platform through its public API only.
//
//	E2E_BASE_URL   public URL of the platform (default http://localhost:8080, the dev edge gateway)
//	E2E_AUTH       "keycloak" (default) or "dev" (gateway running with AUTH_MODE=dev)
//	E2E_KEYCLOAK_URL, E2E_CLIENT_ID   Keycloak base URL and public client
//	E2E_USER_A / E2E_PASS_A, E2E_USER_B / E2E_PASS_B   two users in two different tenants
//
// The defaults match the dev environment (deploy/auth/dev). Every run writes
// documents containing a random marker word and asks about that marker, so
// assertions hold no matter what the tenants already contain.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

var base = env("E2E_BASE_URL", "http://localhost:8080")

type client struct {
	t     *testing.T
	token string
	name  string
}

var (
	authMode    = env("E2E_AUTH", "keycloak")
	keycloakURL = env("E2E_KEYCLOAK_URL", base)
	realmURL    = keycloakURL + "/realms/" + env("E2E_REALM", "durable-ai")
	users       = map[string][2]string{
		"A": {env("E2E_USER_A", "alice"), env("E2E_PASS_A", "alice-dev-password")},
		"B": {env("E2E_USER_B", "bob"), env("E2E_PASS_B", "bob-dev-password")},
	}
)

func tokenFor(t *testing.T, who string) string {
	t.Helper()
	if authMode == "dev" {
		return map[string]string{"A": "dev:e2e-acme:alice", "B": "dev:e2e-globex:bob"}[who]
	}
	form := url.Values{"grant_type": {"password"}, "client_id": {env("E2E_CLIENT_ID", "durable-ai-web")},
		"username": {users[who][0]}, "password": {users[who][1]}, "scope": {"openid"}}
	res, err := http.PostForm(realmURL+"/protocol/openid-connect/token", form)
	if err != nil {
		t.Fatalf("token request: %v", err)
	}
	defer res.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error_description"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out.AccessToken == "" {
		t.Fatalf("no access token for user %s: HTTP %d %s", who, res.StatusCode, out.Error)
	}
	return out.AccessToken
}

func claims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	_ = json.Unmarshal(raw, &c)
	return c
}

func newClient(t *testing.T, who string) *client {
	return &client{t: t, token: tokenFor(t, who), name: who}
}

func (c *client) do(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, rd)
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (c *client) must(method, path string, body any, want int, out any) {
	c.t.Helper()
	code, b := c.do(method, path, body)
	if code != want {
		c.t.Fatalf("user %s: %s %s = %d, want %d: %s", c.name, method, path, code, want, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("decode %s %s: %v: %s", method, path, err, b)
		}
	}
}

type document struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	ChunkCount int    `json:"chunk_count"`
	Error      string `json:"error"`
}

type run struct {
	ID        string   `json:"id"`
	SessionID string   `json:"session_id"`
	Status    string   `json:"status"`
	Plan      []string `json:"plan"`
	Answer    string   `json:"answer"`
	Error     string   `json:"error"`
	Citations []struct {
		N     int    `json:"n"`
		DocID string `json:"doc_id"`
	} `json:"citations"`
	Steps []struct {
		Kind string `json:"kind"`
	} `json:"steps"`
}

func marker() string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return "zq" + hex.EncodeToString(b[:])
}

// upload registers, uploads and completes a document, then waits for ingestion.
func (c *client) upload(name, content string) document {
	c.t.Helper()
	var created struct {
		Document document `json:"document"`
		Upload   struct {
			Method  string            `json:"method"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"upload"`
	}
	c.must("POST", "/v1/documents", map[string]any{"filename": name, "content_type": "text/markdown", "size": len(content)}, 201, &created)
	req, _ := http.NewRequest(created.Upload.Method, created.Upload.URL, strings.NewReader(content))
	for k, v := range created.Upload.Headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode/100 != 2 {
		c.t.Fatalf("upload to presigned URL failed: %v %v", err, res)
	}
	res.Body.Close()
	c.must("POST", "/v1/documents/"+created.Document.ID+"/complete", nil, 202, nil)
	return c.waitDoc(created.Document.ID, "indexed")
}

func (c *client) waitDoc(id, want string) document {
	c.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	var d document
	for time.Now().Before(deadline) {
		c.must("GET", "/v1/documents/"+id, nil, 200, &d)
		if d.Status == want {
			return d
		}
		if d.Status == "failed" {
			c.t.Fatalf("document %s failed: %s", id, d.Error)
		}
		time.Sleep(500 * time.Millisecond)
	}
	c.t.Fatalf("document %s did not reach %q (last: %q)", id, want, d.Status)
	return d
}

// ask starts a run and follows it over the SSE stream until it reaches a
// final status or the given status. It returns the statuses seen, in order.
func (c *client) ask(body map[string]any, until string) (run, []string) {
	c.t.Helper()
	var r run
	c.must("POST", "/v1/research", body, 202, &r)
	return c.follow(r.ID, until)
}

func (c *client) follow(id, until string) (run, []string) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/v1/research/"+id+"/events", nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("open event stream: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		c.t.Fatalf("event stream: HTTP %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var (
		last run
		seen []string
	)
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		if err := json.Unmarshal([]byte(line[6:]), &last); err != nil {
			c.t.Fatalf("bad event: %v", err)
		}
		if len(seen) == 0 || seen[len(seen)-1] != last.Status {
			seen = append(seen, last.Status)
		}
		switch last.Status {
		case until, "completed", "failed", "rejected", "expired", "cancelled":
			return last, seen
		}
	}
	c.t.Fatalf("event stream for %s ended early at %q (seen %v): %v", id, last.Status, seen, sc.Err())
	return last, seen
}

// eventually retries until the vector index, which updates asynchronously,
// reflects a write.
func eventually(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func TestRejectsMissingAndInvalidTokens(t *testing.T) {
	for _, auth := range []string{"", "Bearer nonsense", "Basic abc"} {
		req, _ := http.NewRequest("GET", base+"/v1/documents", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("Authorization=%q: got %d, want 401", auth, res.StatusCode)
		}
	}
}

func TestIngestResearchAndIsolation(t *testing.T) {
	a, b := newClient(t, "A"), newClient(t, "B")
	m := marker()
	engine := "quux" + m
	content := fmt.Sprintf("# Ledger design\n\nThe %s protocol stores its ledger in the %s engine. It was chosen for durability.\n\n"+
		"## Unrelated\n\nBananas are rich in potassium.\n", m, engine)
	question := fmt.Sprintf("Where does the %s protocol store its ledger?", m)

	doc := a.upload("ledger-"+m+".md", content)
	if doc.ChunkCount < 2 {
		t.Fatalf("expected at least 2 chunks, got %d", doc.ChunkCount)
	}

	// Completing again must not ingest twice or fail.
	a.must("POST", "/v1/documents/"+doc.ID+"/complete", nil, 202, nil)
	a.waitDoc(doc.ID, "indexed")

	t.Run("approval gate then answer with citation", func(t *testing.T) {
		var final run
		eventually(t, "the new document to be searchable", func() bool {
			waiting, seen := a.ask(map[string]any{"question": question, "require_approval": true}, "awaiting_approval")
			if waiting.Status != "awaiting_approval" || len(waiting.Plan) == 0 {
				t.Fatalf("expected to pause for approval with a plan, got %q (seen %v)", waiting.Status, seen)
			}
			// A second approval attempt after the first must be refused, not double-applied.
			a.must("POST", "/v1/research/"+waiting.ID+"/approval", map[string]any{"approved": true, "comment": "ok"}, 202, nil)
			final, _ = a.follow(waiting.ID, "completed")
			return strings.Contains(final.Answer, engine)
		})
		if final.Status != "completed" || len(final.Citations) == 0 {
			t.Fatalf("status=%s citations=%d answer=%q error=%q", final.Status, len(final.Citations), final.Answer, final.Error)
		}
		cited := false
		for _, c := range final.Citations {
			cited = cited || c.DocID == doc.ID
		}
		if !cited {
			t.Fatalf("the answer does not cite the uploaded document: %+v", final.Citations)
		}
		code, _ := a.do("POST", "/v1/research/"+final.ID+"/approval", map[string]any{"approved": true})
		if code != 409 {
			t.Errorf("approving a finished run: got %d, want 409", code)
		}

		t.Run("other tenant cannot see the run, its stream, or the document", func(t *testing.T) {
			for _, path := range []string{"/v1/research/" + final.ID, "/v1/research/" + final.ID + "/events", "/v1/documents/" + doc.ID} {
				if code, _ := b.do("GET", path, nil); code != 404 {
					t.Errorf("tenant B GET %s = %d, want 404", path, code)
				}
			}
			for _, tc := range []struct{ method, path string }{
				{"DELETE", "/v1/research/" + final.ID},
				{"DELETE", "/v1/documents/" + doc.ID}, {"POST", "/v1/documents/" + doc.ID + "/complete"}} {
				if code, _ := b.do(tc.method, tc.path, nil); code != 404 {
					t.Errorf("tenant B %s %s = %d, want 404", tc.method, tc.path, code)
				}
			}
			// 404 if the caller may approve in their own tenant, 403 if they may not approve at all.
			if code, _ := b.do("POST", "/v1/research/"+final.ID+"/approval", map[string]any{"approved": true}); code != 404 && code != 403 {
				t.Errorf("tenant B approving tenant A's run = %d, want 403 or 404", code)
			}
		})

		t.Run("follow-up question in the same session", func(t *testing.T) {
			next, _ := a.ask(map[string]any{"question": "Why was the " + engine + " engine chosen?", "session_id": final.SessionID}, "completed")
			if next.Status != "completed" || next.SessionID != final.SessionID {
				t.Fatalf("follow-up: status=%s session=%s error=%q", next.Status, next.SessionID, next.Error)
			}
		})
	})

	t.Run("other tenant gets no answer from this tenant's documents", func(t *testing.T) {
		got, _ := b.ask(map[string]any{"question": question}, "completed")
		if got.Status != "completed" {
			t.Fatalf("tenant B run: %s %s", got.Status, got.Error)
		}
		if strings.Contains(got.Answer, engine) || len(got.Citations) != 0 {
			t.Fatalf("tenant B received tenant A's content: %q %+v", got.Answer, got.Citations)
		}
	})

	t.Run("rejected plan ends the run without research", func(t *testing.T) {
		waiting, _ := a.ask(map[string]any{"question": question, "require_approval": true}, "awaiting_approval")
		a.must("POST", "/v1/research/"+waiting.ID+"/approval", map[string]any{"approved": false, "comment": "not now"}, 202, nil)
		final, _ := a.follow(waiting.ID, "rejected")
		if final.Status != "rejected" || final.Answer != "" {
			t.Fatalf("status=%s answer=%q", final.Status, final.Answer)
		}
		for _, s := range final.Steps {
			if s.Kind == "search" {
				t.Fatal("a rejected run must not search")
			}
		}
	})

	t.Run("cancel stops a waiting run", func(t *testing.T) {
		waiting, _ := a.ask(map[string]any{"question": question, "require_approval": true}, "awaiting_approval")
		a.must("DELETE", "/v1/research/"+waiting.ID, nil, 202, nil)
		var got run
		a.must("GET", "/v1/research/"+waiting.ID, nil, 200, &got)
		if got.Status != "cancelled" {
			t.Fatalf("status=%s", got.Status)
		}
		// The terminated workflow must not be resumable.
		if code, _ := a.do("POST", "/v1/research/"+waiting.ID+"/approval", map[string]any{"approved": true}); code != 409 {
			t.Errorf("approving a cancelled run: got %d, want 409", code)
		}
	})

	t.Run("delete removes the document from search", func(t *testing.T) {
		a.must("DELETE", "/v1/documents/"+doc.ID, nil, 202, nil)
		eventually(t, "the document record to be removed", func() bool {
			code, _ := a.do("GET", "/v1/documents/"+doc.ID, nil)
			return code == 404
		})
		eventually(t, "deleted chunks to leave the index", func() bool {
			got, _ := a.ask(map[string]any{"question": question}, "completed")
			return !strings.Contains(got.Answer, engine)
		})
	})
}

func TestValidation(t *testing.T) {
	a := newClient(t, "A")
	cases := []struct {
		path string
		body map[string]any
		want int
	}{
		{"/v1/documents", map[string]any{"filename": "x.exe", "content_type": "application/octet-stream", "size": 10}, 415},
		{"/v1/documents", map[string]any{"filename": "x.md", "size": 0}, 413},
		{"/v1/documents", map[string]any{"filename": "x.md", "size": 1 << 40}, 413},
		{"/v1/documents", map[string]any{"filename": "x.md", "size": 5, "tenant_id": "other"}, 400},
		{"/v1/research", map[string]any{"question": ""}, 400},
		{"/v1/research", map[string]any{"question": "ok", "session_id": "bad id!"}, 400},
		{"/v1/research", map[string]any{"question": "ok", "tenant_id": "other"}, 400},
	}
	for _, tc := range cases {
		if code, body := a.do("POST", tc.path, tc.body); code != tc.want {
			t.Errorf("POST %s %v = %d, want %d: %s", tc.path, tc.body, code, tc.want, body)
		}
	}
}

// Approval is a role, not a default: a user without it cannot approve even
// their own run.
func TestApprovalRequiresTheApproverRole(t *testing.T) {
	if authMode != "keycloak" {
		t.Skip("needs Keycloak roles")
	}
	b := newClient(t, "B") // has the "user" role only
	waiting, _ := b.ask(map[string]any{"question": "anything at all?", "require_approval": true}, "awaiting_approval")
	if code, _ := b.do("POST", "/v1/research/"+waiting.ID+"/approval", map[string]any{"approved": true}); code != 403 {
		t.Errorf("non-approver approving their own run: got %d, want 403", code)
	}
	b.must("DELETE", "/v1/research/"+waiting.ID, nil, 202, nil)
}

// A user's tenant comes from a Keycloak attribute only an administrator may
// set. If users could edit it, they could mint themselves a token for any
// tenant, and every isolation check in the platform would be worthless.
func TestUserCannotChangeOwnTenant(t *testing.T) {
	if authMode != "keycloak" {
		t.Skip("needs Keycloak")
	}
	token := tokenFor(t, "A")
	before, _ := claims(t, token)["tenant"].(string)
	if before == "" {
		t.Fatal("token has no tenant claim")
	}
	body, _ := json.Marshal(map[string]any{"username": users["A"][0], "email": "alice@acme.test", "firstName": "Alice",
		"lastName": "Acme", "attributes": map[string][]string{"tenant": {"globex"}}})
	req, _ := http.NewRequest("POST", realmURL+"/account/", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	t.Logf("self-service attempt to change tenant: HTTP %d", res.StatusCode)
	if res.StatusCode == 401 || res.StatusCode == 403 {
		t.Log("the account API refused the token outright; the attribute policy was not reached")
	}
	if after, _ := claims(t, tokenFor(t, "A"))["tenant"].(string); after != before {
		t.Fatalf("user changed their own tenant from %q to %q", before, after)
	}
}

// A token signed by someone else, or meant for another audience, is refused
// even if its claims look right.
func TestRejectsForgedToken(t *testing.T) {
	// Header and payload of a plausible token with the signature of nothing.
	forged := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"nope"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"`+realmURL+`","aud":"durable-ai-api","sub":"x","tenant":"acme","exp":4102444800}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte("not-a-signature"))
	for name, tok := range map[string]string{"forged signature": forged,
		"alg none": base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + strings.Split(forged, ".")[1] + "."} {
		req, _ := http.NewRequest("GET", base+"/v1/documents", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("%s: got %d, want 401", name, res.StatusCode)
		}
	}
}
