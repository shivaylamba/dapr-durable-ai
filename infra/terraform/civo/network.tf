# Private network for the cluster nodes and the load balancer.
# (civo_vpc_network / civo_vpc_firewall / civo_vpc_reserved_ip are the current
# names; the provider deprecates civo_network, civo_firewall, civo_reserved_ip.)
resource "civo_vpc_network" "this" {
  label   = var.name
  region  = var.region
  cidr_v4 = var.network_cidr
}

# One firewall for the cluster nodes and for the edge load balancer (the
# gateway's Service refers to it, see the edge_service_annotations output).
# Inbound: HTTP and HTTPS from anywhere, the Kubernetes API from operators.
# Nothing else is open: no SSH, no NodePort range.
resource "civo_vpc_firewall" "cluster" {
  name       = "${var.name}-cluster"
  region     = var.region
  network_id = civo_vpc_network.this.id

  # Must be false when rules are declared here; otherwise Civo adds its
  # default rules, which open every port.
  create_default_rules = false

  ingress_rule {
    label      = "http"
    protocol   = "tcp"
    port_range = "80"
    cidr       = ["0.0.0.0/0"]
    action     = "allow"
  }

  ingress_rule {
    label      = "https"
    protocol   = "tcp"
    port_range = "443"
    cidr       = ["0.0.0.0/0"]
    action     = "allow"
  }

  ingress_rule {
    label      = "kubernetes-api"
    protocol   = "tcp"
    port_range = "6443"
    cidr       = var.operator_cidrs
    action     = "allow"
  }

  # Outbound is unrestricted: image registries, MongoDB Atlas, the model
  # providers and Let's Encrypt. Pod-level egress is restricted by the
  # NetworkPolicies in the Helm chart, not here.
  egress_rule {
    label      = "all-tcp"
    protocol   = "tcp"
    port_range = "1-65535"
    cidr       = ["0.0.0.0/0"]
    action     = "allow"
  }

  egress_rule {
    label      = "all-udp"
    protocol   = "udp"
    port_range = "1-65535"
    cidr       = ["0.0.0.0/0"]
    action     = "allow"
  }

  egress_rule {
    label    = "icmp"
    protocol = "icmp"
    cidr     = ["0.0.0.0/0"]
    action   = "allow"
  }
}

# A static public address for the edge gateway. DNS points here (dns.tf), and
# the load balancer that Envoy Gateway's Service creates later claims it
# through the kubernetes.civo.com/ipv4-address annotation. The address
# therefore survives the Service being deleted and recreated.
resource "civo_vpc_reserved_ip" "edge" {
  name   = "${var.name}-edge"
  region = var.region
}
