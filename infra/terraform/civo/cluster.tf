locals {
  # Node labels that workloads select on. The pool label of Civo itself is not
  # documented as a stable node label, so the pools carry an explicit one.
  pool_label_key = "durable-ai/pool"
}

resource "civo_kubernetes_cluster" "this" {
  name       = var.name
  region     = var.region
  network_id = civo_vpc_network.this.id

  firewall_id = civo_vpc_firewall.cluster.id

  cluster_type       = "k3s"
  cni                = "cilium" # immutable after creation
  kubernetes_version = var.kubernetes_version
  applications       = var.cluster_applications
  tags               = "durable-ai terraform"

  # The Helm provider needs credentials to install Argo CD (providers.tf).
  # This stores the cluster-admin kubeconfig in state: see README.md, "State".
  write_kubeconfig = true

  # The cluster's built-in pool. Exactly one pool can be declared here; the
  # application pool is a separate resource below.
  pools {
    label      = "system"
    size       = var.system_pool.size
    node_count = var.system_pool.node_count
    labels     = merge({ (local.pool_label_key) = "system" }, var.system_pool.labels)

    dynamic "taint" {
      for_each = var.system_pool.taints
      content {
        key    = taint.value.key
        value  = taint.value.value
        effect = taint.value.effect
      }
    }
  }

  timeouts {
    create = "30m"
    update = "30m"
    delete = "30m"
  }

  lifecycle {
    # The cluster holds state on its volumes: Kafka logs, the Keycloak
    # database and the Dapr Scheduler's etcd. Destroying it is a deliberate,
    # two-step act (README.md, "Destroy").
    #
    # The provider has no replace-on-change arguments on this resource. It
    # refuses to change network_id, cluster_type, cni, applications and the
    # size of this pool on an existing cluster: changing any of them means a
    # new cluster and a migration, not an apply.
    prevent_destroy = true
  }
}

resource "civo_kubernetes_node_pool" "workloads" {
  cluster_id = civo_kubernetes_cluster.this.id
  region     = var.region

  label      = "workloads"
  size       = var.workloads_pool.size
  node_count = var.workloads_pool.node_count
  labels     = merge({ (local.pool_label_key) = "workloads" }, var.workloads_pool.labels)

  dynamic "taint" {
    for_each = var.workloads_pool.taints
    content {
      key    = taint.value.key
      value  = taint.value.value
      effect = taint.value.effect
    }
  }
}

# Warns on every plan and apply if Traefik is installed after all, which means
# var.cluster_applications did not name the default application correctly.
check "traefik_removed" {
  assert {
    condition = !anytrue([
      for app in civo_kubernetes_cluster.this.installed_applications :
      app.installed && can(regex("(?i)traefik", app.application))
    ])
    error_message = "Traefik is installed in the cluster. The platform's edge is Envoy Gateway; check var.cluster_applications against `civo kubernetes applications ls`. The applications argument is immutable, so fixing it means recreating the cluster."
  }
}
