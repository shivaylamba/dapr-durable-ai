# ---------------------------------------------------------------------------
# General
# ---------------------------------------------------------------------------

variable "name" {
  description = "Name of the environment. Prefixes every resource: the network, firewall, cluster, reserved IP and object stores."
  type        = string
  default     = "durable-ai-prod"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,38}[a-z0-9]$", var.name))
    error_message = "Use 3-40 lowercase letters, digits and hyphens, starting with a letter: the name is also part of the object store (bucket) names."
  }
}

variable "region" {
  description = "Civo region for every resource, as shown by `civo region ls`."
  type        = string
  default     = "LON1"
}

# ---------------------------------------------------------------------------
# Network
# ---------------------------------------------------------------------------

variable "network_cidr" {
  description = "IPv4 CIDR of the private network. Leave null to let Civo allocate one."
  type        = string
  default     = null

  validation {
    condition     = var.network_cidr == null || can(cidrhost(var.network_cidr, 0))
    error_message = "network_cidr must be a valid IPv4 CIDR, for example 10.20.0.0/24."
  }
}

variable "operator_cidrs" {
  description = "CIDRs allowed to reach the Kubernetes API (port 6443): office or VPN egress addresses and the machine or CI runner that runs Terraform. No default on purpose."
  type        = list(string)

  validation {
    condition     = length(var.operator_cidrs) > 0 && alltrue([for c in var.operator_cidrs : can(cidrhost(c, 0))])
    error_message = "operator_cidrs needs at least one valid CIDR, for example [\"203.0.113.10/32\"]."
  }

  validation {
    condition     = alltrue([for c in var.operator_cidrs : !endswith(c, "/0")])
    error_message = "operator_cidrs must not open the Kubernetes API to the whole internet (/0)."
  }
}

# ---------------------------------------------------------------------------
# Cluster
# ---------------------------------------------------------------------------

variable "kubernetes_version" {
  description = "Exact k3s version, for example 1.32.5-k3s1. List the versions Civo offers with `civo kubernetes versions`. Changing it upgrades the cluster in place."
  type        = string

  validation {
    condition     = can(regex("^[0-9]+\\.[0-9]+\\.[0-9]+-k3s[0-9]+$", var.kubernetes_version))
    error_message = "kubernetes_version must look like 1.32.5-k3s1."
  }
}

variable "cluster_applications" {
  description = "Civo marketplace applications for the cluster. A leading '-' removes a default application: the default removes Traefik because the platform runs Envoy Gateway. Names are case-sensitive (`civo kubernetes applications ls`). Immutable after the cluster is created."
  type        = string
  default     = "-Traefik-v2-nodeport"
}

variable "system_pool" {
  description = "Node pool for platform components (Dapr control plane, operators, Argo CD, Envoy Gateway). Sizes come from `civo kubernetes size`. The size of this pool cannot be changed after creation; node_count can."
  type = object({
    size       = optional(string, "g4s.kube.medium")
    node_count = optional(number, 3)
    labels     = optional(map(string), {})
    taints = optional(list(object({
      key    = string
      value  = string
      effect = string
    })), [])
  })
  default = {}

  validation {
    condition     = var.system_pool.node_count >= 1
    error_message = "system_pool.node_count must be at least 1."
  }

  validation {
    condition     = alltrue([for t in var.system_pool.taints : contains(["NoSchedule", "PreferNoSchedule", "NoExecute"], t.effect)])
    error_message = "Taint effects must be NoSchedule, PreferNoSchedule or NoExecute."
  }
}

variable "workloads_pool" {
  description = "Node pool for the application services (gateway, ingest, knowledge, agent, web). Sizes come from `civo kubernetes size`."
  type = object({
    size       = optional(string, "g4s.kube.large")
    node_count = optional(number, 3)
    labels     = optional(map(string), {})
    taints = optional(list(object({
      key    = string
      value  = string
      effect = string
    })), [])
  })
  default = {}

  validation {
    condition     = var.workloads_pool.node_count >= 1
    error_message = "workloads_pool.node_count must be at least 1."
  }

  validation {
    condition     = alltrue([for t in var.workloads_pool.taints : contains(["NoSchedule", "PreferNoSchedule", "NoExecute"], t.effect)])
    error_message = "Taint effects must be NoSchedule, PreferNoSchedule or NoExecute."
  }
}

# ---------------------------------------------------------------------------
# Object storage
# ---------------------------------------------------------------------------

variable "documents_bucket_size_gb" {
  description = "Maximum size in GB of the object store that holds uploaded documents."
  type        = number
  default     = 500
}

variable "backups_bucket_size_gb" {
  description = "Maximum size in GB of the object store that holds backups (CloudNativePG base backups and WAL, Dapr Scheduler etcd snapshots)."
  type        = number
  default     = 500
}

# ---------------------------------------------------------------------------
# DNS
# ---------------------------------------------------------------------------

variable "domain" {
  description = "DNS zone of the platform, for example example.com. The edge hostnames are created below it (app.<domain>, auth.<domain>)."
  type        = string

  validation {
    condition     = can(regex("^([a-z0-9]([a-z0-9-]*[a-z0-9])?\\.)+[a-z]{2,}$", var.domain))
    error_message = "domain must be a lowercase DNS name without a trailing dot, for example example.com."
  }
}

variable "dns_zone_mode" {
  description = "How the zone for var.domain is handled: \"create\" registers it in Civo DNS, \"existing\" looks up a zone that is already in Civo DNS, \"external\" creates no DNS resources (point the records at the edge_ip output yourself)."
  type        = string
  default     = "create"

  validation {
    condition     = contains(["create", "existing", "external"], var.dns_zone_mode)
    error_message = "dns_zone_mode must be create, existing or external."
  }
}

variable "edge_hostnames" {
  description = "Host labels below var.domain that resolve to the edge gateway's load balancer."
  type        = set(string)
  default     = ["app", "auth"]
}

variable "dns_ttl" {
  description = "TTL in seconds of the edge DNS records."
  type        = number
  default     = 300

  validation {
    condition     = var.dns_ttl >= 60
    error_message = "Civo DNS does not accept a TTL below 60 seconds."
  }
}

# ---------------------------------------------------------------------------
# GitOps bootstrap
# ---------------------------------------------------------------------------

variable "enable_gitops_bootstrap" {
  description = "Install Argo CD and the root Application. Set to false to create only the cloud resources, for example on a first apply from a network that cannot reach the cluster API yet."
  type        = bool
  default     = true
}

variable "argocd_chart_version" {
  description = "Version of the argo-cd Helm chart (https://argoproj.github.io/argo-helm). 10.20.12 ships Argo CD v3.6.6."
  type        = string
  default     = "10.20.12"
}

variable "argocd_apps_chart_version" {
  description = "Version of the argocd-apps Helm chart, which renders the root Application."
  type        = string
  default     = "2.0.10"
}

variable "repo_url" {
  description = "Git repository Argo CD deploys from, for example https://github.com/acme/dapr-durable-ai.git. A private repository needs a repository credential in Argo CD (README.md, \"Private repository\")."
  type        = string
}

variable "revision" {
  description = "Branch, tag or commit the root Application tracks."
  type        = string
  default     = "main"
}

variable "root_app_path" {
  description = "Path in the repository that holds the app-of-apps: the Argo CD Applications for everything else."
  type        = string
  default     = "deploy/platform/argocd/prod"
}
