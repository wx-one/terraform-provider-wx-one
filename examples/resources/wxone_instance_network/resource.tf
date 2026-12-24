data "wxone_project" "default" {
  name = "default"
}

variable "instance_id" {}
variable "network_id" {}

resource "wxone_instance_network" "backend" {
  project_id  = data.wxone_project.default.id
  instance_id = var.instance_id
  network_id  = var.network_id
}

# set this up in the instance
output "guest_config" {
  value = wxone_instance_network.backend.guest_config
}
