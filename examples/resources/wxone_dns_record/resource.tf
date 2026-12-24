data "wxone_project" "default" {
  name = "default"
}

resource "wxone_dns_zone" "example" {
  project_id = data.wxone_project.default.id
  domain     = "example.com"
}

resource "wxone_floatingIP" "web" {
  project_id = data.wxone_project.default.id
}

resource "wxone_dns_record" "www" {
  project_id = data.wxone_project.default.id
  zone_id    = wxone_dns_zone.example.id
  name       = "www.example.com"
  type       = "A"
  ttl        = 300
  records    = [wxone_floatingIP.web.ip]
}

# the priority is part of the value
resource "wxone_dns_record" "mail" {
  project_id = data.wxone_project.default.id
  zone_id    = wxone_dns_zone.example.id
  name       = "example.com"
  type       = "MX"
  records    = ["10 mail1.example.com", "20 mail2.example.com"]
}

# all texts of a name belong into one resource
resource "wxone_dns_record" "txt" {
  project_id = data.wxone_project.default.id
  zone_id    = wxone_dns_zone.example.id
  name       = "example.com"
  type       = "TXT"
  records    = ["v=spf1 mx -all"]
}
