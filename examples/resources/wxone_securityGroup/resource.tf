data "wxone_project" "default" {}

resource "wxone_securityGroup" "example" {
  name       = "web"
  project_id = data.wxone_project.default.id
  rules = [
    {
      name        = "https"
      description = "HTTPS from everywhere"
      direction   = "ingress"
      ether_type  = "IPv4"
      priority    = 1
      ports       = "80,443"
      protocol    = "tcp"
      cidr        = "0.0.0.0/0"
      action      = "accept"
    }
  ]
}
