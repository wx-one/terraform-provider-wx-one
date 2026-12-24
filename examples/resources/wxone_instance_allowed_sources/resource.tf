data "wxone_project" "default" {
  name = "default"
}

variable "instance_ids" {
  type = set(string)
}

resource "wxone_floatingIP" "shared" {
  project_id = data.wxone_project.default.id
}

# Two instances share an address, as with keepalived: both may send from it.
resource "wxone_instance_allowed_sources" "web" {
  for_each = var.instance_ids

  project_id      = data.wxone_project.default.id
  instance_id     = each.value
  allowed_sources = ["${wxone_floatingIP.shared.ip}/32"]
}
