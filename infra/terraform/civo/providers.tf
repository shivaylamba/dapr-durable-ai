# The API key is read from the CIVO_TOKEN environment variable. The provider's
# "token" argument is deprecated because it ends up in state; do not set it.
provider "civo" {
  region = var.region
}

locals {
  # Client certificate credentials from the cluster's kubeconfig. try() keeps
  # the configuration evaluable while the cluster does not exist yet.
  kubeconfig = try(yamldecode(civo_kubernetes_cluster.this.kubeconfig), null)
  kube = {
    host                   = try(local.kubeconfig.clusters[0].cluster.server, null)
    cluster_ca_certificate = try(base64decode(local.kubeconfig.clusters[0].cluster["certificate-authority-data"]), null)
    client_certificate     = try(base64decode(local.kubeconfig.users[0].user["client-certificate-data"]), null)
    client_key             = try(base64decode(local.kubeconfig.users[0].user["client-key-data"]), null)
  }
}

# Used only by bootstrap.tf to install Argo CD. The machine that runs
# Terraform must be inside var.operator_cidrs to reach the Kubernetes API.
provider "helm" {
  kubernetes = {
    host                   = local.kube.host
    cluster_ca_certificate = local.kube.cluster_ca_certificate
    client_certificate     = local.kube.client_certificate
    client_key             = local.kube.client_key
  }
}
