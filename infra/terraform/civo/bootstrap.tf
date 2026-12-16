# GitOps bootstrap: Argo CD and one root Application. Everything else on the
# cluster (Dapr, Strimzi, CloudNativePG, Keycloak, Envoy Gateway, the services)
# is declared in git under var.root_app_path and deployed by Argo CD.
#
# Terraform keeps owning the Argo CD installation itself: upgrade it by
# changing var.argocd_chart_version. Do not add an Application for Argo CD to
# the app-of-apps, or the two will take turns reverting each other.

locals {
  argocd_namespace = "argocd"
}

resource "helm_release" "argocd" {
  count = var.enable_gitops_bootstrap ? 1 : 0

  name             = "argocd"
  namespace        = local.argocd_namespace
  create_namespace = true

  repository = "https://argoproj.github.io/argo-helm"
  chart      = "argo-cd"
  version    = var.argocd_chart_version

  wait    = true
  timeout = 900

  values = [yamlencode({
    global = {
      # Platform components run on the system pool.
      nodeSelector = {
        "kubernetes.io/os"     = "linux"
        (local.pool_label_key) = "system"
      }
    }
    # No SSO is configured at bootstrap. Argo CD is not exposed through the
    # edge gateway: reach it with a port-forward (README.md).
    dex = {
      enabled = false
    }
  })]

  # Nodes of both pools exist before anything is scheduled.
  depends_on = [civo_kubernetes_node_pool.workloads]
}

# The app-of-apps. It is a second release because the Application kind only
# exists once the argo-cd chart has installed its CRDs.
resource "helm_release" "root_app" {
  count = var.enable_gitops_bootstrap ? 1 : 0

  name      = "root"
  namespace = local.argocd_namespace

  repository = "https://argoproj.github.io/argo-helm"
  chart      = "argocd-apps"
  version    = var.argocd_apps_chart_version

  values = [yamlencode({
    applications = {
      root = {
        namespace = local.argocd_namespace
        project   = "default"
        source = {
          repoURL        = var.repo_url
          targetRevision = var.revision
          path           = var.root_app_path
        }
        destination = {
          server    = "https://kubernetes.default.svc"
          namespace = local.argocd_namespace
        }
        syncPolicy = {
          automated = {
            prune    = true
            selfHeal = true
          }
        }
        # No resources-finalizer on purpose: removing this release (or
        # `terraform destroy`) must not cascade into deleting the platform.
        # Teardown is an explicit step (README.md, "Destroy").
      }
    }
  })]

  depends_on = [helm_release.argocd]
}
