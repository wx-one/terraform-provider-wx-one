data "wxone_project" "default" {
  name = "default"
}

variable "instance_id" {}

resource "wxone_floating_ipv6" "web" {
  project_id = data.wxone_project.default.id
}

resource "wxone_floating_ipv6_attachment" "web" {
  project_id       = data.wxone_project.default.id
  floating_ipv6_id = wxone_floating_ipv6.web.id
  instance_id      = var.instance_id
}
