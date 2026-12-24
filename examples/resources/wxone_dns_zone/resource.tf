data "wxone_project" "default" {
  name = "default"
}

resource "wxone_dns_zone" "example" {
  project_id = data.wxone_project.default.id
  domain     = "example.com"

  # Takes effect once the zone is active: the first apply warns, the next one
  # after the delegation turns it on.
  dnssec = true
}

# enter these at the registrar of the domain
output "nameservers" {
  value = wxone_dns_zone.example.nameservers
}

# and these once DNSSEC is on
output "ds_records" {
  value = wxone_dns_zone.example.ds_records
}
