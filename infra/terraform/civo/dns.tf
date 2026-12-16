# app.<domain> and auth.<domain> resolve to the reserved IP of the edge
# gateway. The records exist before the load balancer does: the address only
# answers once Envoy Gateway's Service has claimed the reserved IP.

resource "civo_dns_domain_name" "this" {
  count = var.dns_zone_mode == "create" ? 1 : 0

  name = var.domain
}

data "civo_dns_domain_name" "this" {
  count = var.dns_zone_mode == "existing" ? 1 : 0

  name = var.domain
}

locals {
  dns_domain_id = one(concat(
    civo_dns_domain_name.this[*].id,
    data.civo_dns_domain_name.this[*].id,
  ))
}

resource "civo_dns_domain_record" "edge" {
  for_each = var.dns_zone_mode == "external" ? toset([]) : var.edge_hostnames

  domain_id = local.dns_domain_id
  type      = "A"
  name      = each.key
  value     = civo_vpc_reserved_ip.edge.ip
  ttl       = var.dns_ttl
}
