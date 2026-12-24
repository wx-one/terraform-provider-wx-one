data "wxone_project" "default" {
  name = "default"
}

variable "instance_id" {}

resource "wxone_volume" "data" {
  project_id  = data.wxone_project.default.id
  name        = "data"
  size        = 100
  volume_type = "nvme_ssd"
}

resource "wxone_volume_attachment" "data" {
  project_id  = data.wxone_project.default.id
  volume_id   = wxone_volume.data.id
  instance_id = var.instance_id
  device      = "vdb"
}
