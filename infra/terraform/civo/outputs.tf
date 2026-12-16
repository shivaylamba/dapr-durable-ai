# ---------------------------------------------------------------------------
# Cluster
# ---------------------------------------------------------------------------

output "cluster_id" {
  description = "ID of the Kubernetes cluster."
  value       = civo_kubernetes_cluster.this.id
}

output "cluster_name" {
  description = "Name of the Kubernetes cluster, as used by `civo kubernetes config <name>`."
  value       = civo_kubernetes_cluster.this.name
}

output "kubernetes_api_endpoint" {
  description = "Kubernetes API endpoint. Reachable only from var.operator_cidrs."
  value       = civo_kubernetes_cluster.this.api_endpoint
}

output "kubeconfig" {
  description = "Cluster-admin kubeconfig. Write it to a file with `terraform output -raw kubeconfig`."
  value       = civo_kubernetes_cluster.this.kubeconfig
  sensitive   = true
}

output "node_pool_labels" {
  description = "Node label of each pool, for nodeSelector and affinity rules in the GitOps manifests."
  value = {
    system    = { (local.pool_label_key) = "system" }
    workloads = { (local.pool_label_key) = "workloads" }
  }
}

# ---------------------------------------------------------------------------
# Network and edge
# ---------------------------------------------------------------------------

output "network_id" {
  description = "ID of the private network."
  value       = civo_vpc_network.this.id
}

output "firewall_id" {
  description = "ID of the firewall attached to the cluster nodes."
  value       = civo_vpc_firewall.cluster.id
}

output "edge_ip" {
  description = "Reserved public IP of the edge gateway. The edge DNS records point at it."
  value       = civo_vpc_reserved_ip.edge.ip
}

output "edge_service_annotations" {
  description = "Annotations for the LoadBalancer Service of the Envoy Gateway data plane (EnvoyProxy spec.provider.kubernetes.envoyService.annotations). They make the Civo load balancer take the reserved IP and this firewall."
  value = {
    "kubernetes.civo.com/ipv4-address" = civo_vpc_reserved_ip.edge.ip
    "kubernetes.civo.com/firewall-id"  = civo_vpc_firewall.cluster.id
  }
}

output "edge_fqdns" {
  description = "Public hostnames of the platform, by host label."
  value       = { for h in var.edge_hostnames : h => "${h}.${var.domain}" }
}

# ---------------------------------------------------------------------------
# Object storage
# ---------------------------------------------------------------------------

output "documents_bucket" {
  description = "Name of the documents bucket (S3_BUCKET of the gateway and ingest services)."
  value       = civo_object_store.documents.name
}

output "backups_bucket" {
  description = "Name of the backups bucket (CloudNativePG WAL archive, Dapr Scheduler etcd snapshots)."
  value       = civo_object_store.backups.name
}

output "object_store_endpoint" {
  description = "Endpoint of the object stores as reported by Civo. S3 clients use it with path-style addressing."
  value       = civo_object_store.documents.bucket_url
}

output "documents_access_key_id" {
  description = "Access key ID of the documents bucket credential."
  value       = civo_object_store_credential.documents.access_key_id
  sensitive   = true
}

output "documents_secret_access_key" {
  description = "Secret access key of the documents bucket credential. Seal it; never commit it in plaintext (README.md, \"Secrets handover\")."
  value       = civo_object_store_credential.documents.secret_access_key
  sensitive   = true
}

output "backups_access_key_id" {
  description = "Access key ID of the backups bucket credential."
  value       = civo_object_store_credential.backups.access_key_id
  sensitive   = true
}

output "backups_secret_access_key" {
  description = "Secret access key of the backups bucket credential. Seal it; never commit it in plaintext (README.md, \"Secrets handover\")."
  value       = civo_object_store_credential.backups.secret_access_key
  sensitive   = true
}

# ---------------------------------------------------------------------------
# GitOps
# ---------------------------------------------------------------------------

output "argocd_namespace" {
  description = "Namespace of Argo CD, or null when the bootstrap is disabled."
  value       = var.enable_gitops_bootstrap ? local.argocd_namespace : null
}

output "root_application" {
  description = "What the root Argo CD Application tracks."
  value = {
    repo_url = var.repo_url
    revision = var.revision
    path     = var.root_app_path
  }
}
