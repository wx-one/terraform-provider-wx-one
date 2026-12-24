data "wxone_project" "default" {
  name = "default"
}

resource "wxone_floating_ipv6" "web" {
  project_id = data.wxone_project.default.id
}

output "ip" {
  value = wxone_floating_ipv6.web.ip
}
