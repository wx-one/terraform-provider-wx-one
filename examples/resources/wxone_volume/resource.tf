data "wxone_project" "default" {
  name = "default"
}

resource "wxone_volume" "data" {
  project_id  = data.wxone_project.default.id
  name        = "data"
  size        = 100
  volume_type = "nvme_ssd"

  lifecycle {
    prevent_destroy = true
  }
}
