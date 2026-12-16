# Civo infrastructure

Terraform root module for the production environment on Civo: the cloud
resources the platform needs and a GitOps bootstrap. Everything that runs
*on* the cluster is deployed by Argo CD from git, not by Terraform.

## What it creates

| File | Resources | Notes |
|------|-----------|-------|
| `network.tf` | `civo_vpc_network`, `civo_vpc_firewall`, `civo_vpc_reserved_ip` | Private network. Firewall: 80 and 443 from anywhere, 6443 from `operator_cidrs`, nothing else inbound. One reserved public IP for the edge gateway. |
| `cluster.tf` | `civo_kubernetes_cluster`, `civo_kubernetes_node_pool` | k3s, Cilium CNI, pinned version, Traefik removed. Pool `system` (platform components) and pool `workloads` (application services). |
| `storage.tf` | 2 x `civo_object_store`, 2 x `civo_object_store_credential` | `<name>-documents` for uploads; `<name>-backups` for CloudNativePG backups/WAL and Dapr Scheduler etcd snapshots. One credential per bucket. |
| `dns.tf` | `civo_dns_domain_name` (optional), `civo_dns_domain_record` | `app.<domain>` and `auth.<domain>` as A records to the reserved IP. |
| `bootstrap.tf` | 2 x `helm_release` | Argo CD (chart `argo-cd`) and one root `Application` (chart `argocd-apps`) that tracks `root_app_path` in `repo_url`. |

Not created here, on purpose: the load balancer (the Civo cloud controller
creates it for Envoy Gateway's Service), persistent volumes (created from
PersistentVolumeClaims), MongoDB Atlas, any Kubernetes Secret, and anything
else inside the cluster.

## Prerequisites

- Terraform >= 1.10 (`versions.tf`).
- A Civo account and API key, exported as `CIVO_TOKEN`. Nothing in this
  directory reads the key from a file or a variable, and the provider's
  `token` argument is deprecated because it lands in state.
- The [Civo CLI](https://github.com/civo/cli), for the lookups below and for
  the state bucket.
- `kubectl`, and `kubeseal` for the secrets handover.
- The public IP of the machine (or CI runner) that runs Terraform must be in
  `operator_cidrs`: the Helm provider talks to the Kubernetes API on 6443.
- A DNS zone you control.

Values to look up before the first apply:

```sh
civo kubernetes versions          # -> kubernetes_version (exact, e.g. 1.32.5-k3s1)
civo kubernetes size              # -> system_pool.size, workloads_pool.size
civo kubernetes applications ls   # -> confirm the Traefik name in cluster_applications
```

`cluster_applications` defaults to `-Traefik-v2-nodeport`, the name the Civo
CLI documents for a cluster without Traefik. The marketplace listing also
shows the application as `traefik2-nodeport`. The argument is case-sensitive
and **immutable once the cluster exists**, so confirm the name first. A `check`
block warns on every plan if Traefik is installed anyway.

## State

State holds the cluster-admin kubeconfig and both object store secret keys in
plaintext. Treat it as a credential: store it encrypted, restrict who can read
it, and never commit `*.tfstate` or `terraform.tfvars` (both are in
`.gitignore`).

The intended backend is a Civo Object Store through Terraform's `s3` backend.
`versions.tf` carries the block as a commented example because backend
configuration cannot use variables.

The state bucket cannot be created by the configuration that stores its state
in it. Create it once, out of band:

```sh
civo objectstore create durable-ai-tfstate --region LON1
civo objectstore credential ls                              # the bucket's access key
civo objectstore credential export --access-key=<access key>
# prints AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY: export them, keep them in
# the CI secret store, and do not reuse them for anything else
```

Then uncomment the `backend "s3"` block, set `bucket`, `region` and the
`endpoints.s3` URL of the region, and run `terraform init`. If you already
applied with local state, `terraform init -migrate-state` moves it.

Two things to know about this backend:

- **Locking.** `use_lockfile = true` locks with an object next to the state
  and depends on conditional writes. Whether Civo Object Store honours them
  has not been verified for this repository: run two plans at once and check
  that the second is refused. Until then, serialise applies (one pipeline
  with a concurrency group, no applies from laptops).
- **Encryption.** The bucket is private to its credential, but this
  configuration does not add client-side encryption. If your policy requires
  state encrypted with a key you hold, use a backend that provides it.

Commit `.terraform.lock.hcl` after the first `terraform init`; it pins the
provider checksums.

## Apply

```sh
export CIVO_TOKEN=...            # never in a file
cp terraform.tfvars.example terraform.tfvars   # then edit
terraform init
terraform plan -out tfplan
terraform apply tfplan
```

What happens, in order:

1. Network, firewall, reserved IP, object stores and their credentials.
2. The cluster with the `system` pool, then the `workloads` pool. This takes
   several minutes.
3. DNS zone and records (they point at the reserved IP immediately).
4. Argo CD, then the root Application. From here Argo CD syncs
   `root_app_path` at `revision` and deploys the platform.

Step 4 configures the Helm provider from the kubeconfig of the cluster created
in step 2 of the same run. That is expected to work for a first apply, but it
has not been exercised against a real Civo account from this repository. If
the Helm provider fails to connect, split the run:

```sh
terraform apply -var enable_gitops_bootstrap=false
terraform apply
```

After the apply:

1. **DNS** - see below.
2. **Edge address** - put the `edge_service_annotations` output into the prod
   overlay of the edge gateway, see below.
3. **Bucket names** - the services default to `S3_BUCKET: documents`; the prod
   values must use the `documents_bucket` output, the endpoint
   `https://objectstore.<region in lowercase>.civo.com` and path-style
   addressing.
4. **Secrets** - seal the object store credentials, see below.

The root Application reports an error until `root_app_path` exists in the
repository at `revision`. That is harmless; it syncs once the path is pushed.

## DNS and the edge load balancer

The load balancer does not exist when Terraform runs: the Civo cloud
controller creates it later, when Argo CD has deployed Envoy Gateway and the
`Gateway` resource produces a `LoadBalancer` Service. To avoid a second
Terraform run that reads the address back, the address is fixed up front:

- Terraform reserves a public IP (`edge_ip` output) and points
  `app.<domain>` and `auth.<domain>` at it.
- The Service must then claim that IP. The Civo cloud controller reads two
  annotations on the Service, both in the `edge_service_annotations` output:
  `kubernetes.civo.com/ipv4-address` (the reserved IP) and
  `kubernetes.civo.com/firewall-id` (the firewall from `network.tf`, so the
  load balancer is limited to 80/443 as well).
- With Envoy Gateway the Service is generated, so the annotations go on an
  `EnvoyProxy` resource referenced by the `GatewayClass`
  (`spec.provider.kubernetes.envoyService.annotations`). That resource lives
  in git with the rest of the edge configuration, not here.

Consequences, stated plainly:

- Between the apply and the first sync of the gateway, the hostnames resolve
  to an address where nothing listens.
- If the annotation is missing or wrong, Civo gives the load balancer some
  other public IP and DNS points at the wrong place. Check with
  `kubectl -n envoy-gateway-system get svc` that `EXTERNAL-IP` equals
  `terraform output -raw edge_ip`.
- The IP is passed through git by hand (it is not a secret). It only changes
  if the reserved IP is recreated.

Zone handling (`dns_zone_mode`):

- `create` (default): Terraform adds the zone to Civo DNS. Civo does not serve
  a new zone until you prove ownership: `civo domain show <domain>` prints a
  TXT record to publish at the current DNS host, then
  `civo domain verify <domain>`, then delegate the zone to `ns0.civo.com` and
  `ns1.civo.com` at the registrar. Certificates cannot be issued before the
  names resolve publicly.
- `existing`: the zone is already in Civo DNS; only the records are managed.
- `external`: no DNS resources. Create the A records at your DNS host from
  the `edge_ip` output.

`deploy/edge/base/gateway.yaml` uses the placeholder hostnames
`app.example.com` and `auth.example.com`; the prod overlay has to replace
them with the names in the `edge_fqdns` output.

## Kubeconfig

```sh
terraform output -raw kubeconfig > ~/.kube/durable-ai-prod.yaml
chmod 600 ~/.kube/durable-ai-prod.yaml
export KUBECONFIG=~/.kube/durable-ai-prod.yaml
kubectl get nodes -L durable-ai/pool
```

Or, without touching state: `civo kubernetes config <cluster_name> --save --merge`.
Either way the API only answers from `operator_cidrs`.

Argo CD is not exposed publicly:

```sh
kubectl -n argocd port-forward svc/argocd-server 8081:443
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d
```

## Secrets handover

Terraform creates the object store credentials, so they are in state; that is
unavoidable. It does **not** write them into the cluster. A Secret created by
Terraform would need Terraform to own the application namespaces as well,
which belong to the GitOps tree, and it would put the same secret under two
owners. Instead the credentials are sensitive outputs, sealed once and
committed as SealedSecrets:

```sh
# after Argo CD has deployed the sealed-secrets controller
kubectl create secret generic objectstore -n durable-ai \
  --from-literal=access-key="$(terraform output -raw documents_access_key_id)" \
  --from-literal=secret-key="$(terraform output -raw documents_secret_access_key)" \
  --dry-run=client -o yaml | kubeseal --format yaml > objectstore.sealed.yaml
```

`objectstore` with the keys `access-key` and `secret-key` is the Secret the
services read (`deploy/apps/*.yaml`). Do the same with
`backups_access_key_id` / `backups_secret_access_key` for the Secrets that
CloudNativePG and the Dapr Scheduler backup job expect, in their namespaces.
The backups credential is deliberately separate: the application's key cannot
read or delete backups.

Rotation: `terraform apply -replace=civo_object_store_credential.documents`
is **not** a rotation. The bucket is bound to its credential's access key when
it is created, and the provider's update of an object store only changes its
size, so a new credential would not be attached to the existing bucket. Plan
rotation as a maintenance task and try it on a scratch bucket first.

### Private repository

If `repo_url` is private, Argo CD needs a credential before the root
Application can sync. It is not a Terraform variable, because it would be
stored in state. Add it once after the apply (`argocd repo add ...`, or a
Secret labelled `argocd.argoproj.io/secret-type: repository`), preferably a
read-only deploy key.

## Node pools, labels and taints

Both pools carry the node label `durable-ai/pool` (`system` or `workloads`).
Argo CD is pinned to the `system` pool. The provider supports labels and
taints on pools, and both pool variables accept them, but no taint is set by
default:

- `deploy/charts/app` has no `nodeSelector` or `tolerations` values yet, so
  the application services cannot be steered or tolerate a taint.
- A taint on the `system` pool would also apply to Civo's own add-ons
  (CoreDNS, the cloud controller, CSI), which this configuration does not
  control.
- The provider documents that removing a taint from the configuration does
  not remove it from existing nodes; that needs `kubectl taint ... -`.

Until the chart gains scheduling values, the two pools separate capacity, not
placement.

## Changing things later

| Change | Effect |
|--------|--------|
| `kubernetes_version` | In-place upgrade of the cluster. |
| `*_pool.node_count` | Scales the pool. |
| `operator_cidrs`, firewall rules | Updated in place. |
| `workloads_pool.size` | Refused by the provider on an existing pool. Add a pool of the new size, drain the old one, then remove it. |
| `system_pool.size`, `cni`, `cluster_applications`, the network | Refused by the provider on an existing cluster. These need a new cluster and a migration. |
| `name`, `region` | Renames or moves everything; treat as a new environment. |
| `argocd_chart_version` | Helm upgrade of Argo CD. |
| `repo_url`, `revision`, `root_app_path` | Repoints the root Application. |

The cluster and both object stores have `prevent_destroy = true`: a plan that
would delete them fails instead.

## What it costs to leave running

No prices here; they change. Check <https://www.civo.com/pricing>. What
accrues while the environment exists:

- **Nodes**: by far the largest part. Six by default (3 `system`, 3
  `workloads`), billed by size for as long as they exist, used or not. A
  cluster cannot be stopped, only scaled or destroyed.
- **Object stores**: two, sized by `max_size_gb` (500 GB each by default).
  Check whether Civo bills the allocated size or the usage.
- **Load balancer**: one, created by the edge gateway.
- **Volumes**: one per PersistentVolumeClaim (Kafka, PostgreSQL, the Dapr
  Scheduler, MongoDB if it is in-cluster), billed by size.
- **Reserved IP**: check whether it is billed, in particular while unassigned.
- Outside Civo: MongoDB Atlas and the model and embedding APIs.

To pause spending without losing the environment's shape, lower both
`node_count`s. To stop it, destroy.

## Destroy

`terraform destroy` on its own is wrong twice over: the `prevent_destroy`
guards stop it, and the load balancer and volumes were created by the cluster,
not by Terraform, so they can outlive it and keep costing money.

1. Take final backups and confirm they are in the backups bucket.
2. Stop Argo CD from recreating things:
   ```sh
   kubectl -n argocd scale statefulset argocd-application-controller --replicas=0
   ```
3. Release the load balancer and wait until no `LoadBalancer` Service is left:
   ```sh
   kubectl delete gateways.gateway.networking.k8s.io --all -A
   kubectl get svc -A | grep LoadBalancer
   ```
4. Delete the stateful workloads and their claims (Kafka, the PostgreSQL
   cluster, the Dapr Scheduler, in-cluster MongoDB), then:
   ```sh
   kubectl delete pvc --all -A
   kubectl get pv            # wait until empty
   ```
5. Empty both object stores if you do not want to keep the data; decide this
   deliberately.
6. Lift the guards locally, without committing the change, and destroy:
   ```sh
   sed -i 's/prevent_destroy = true/prevent_destroy = false/' cluster.tf storage.tf
   terraform destroy
   git checkout cluster.tf storage.tf
   ```
7. Check for leftovers: `civo loadbalancer ls`, `civo volume ls`,
   `civo objectstore ls`, `civo ip ls`. Delete the state bucket last, by hand.

## Verification status

- `terraform fmt -check -recursive` is clean and runs in CI together with
  `terraform validate` (`.github/workflows/ci.yml`).
- Argument names were taken from the provider documentation at tag `v1.5.0`
  (`docs/resources/*.md` in `civo/terraform-provider-civo`) and from the Helm
  provider documentation at `v3.3.0`.
- No `plan` or `apply` has been run against a Civo account. The first plan
  against a scratch account is the real test; expect to adjust
  `kubernetes_version`, the node sizes and possibly `cluster_applications`.
