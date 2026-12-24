data "wxone_project" "default" {}

resource "wxone_network" "example" {
  name              = "example"
  availability_zone = "wx_dus_1"
  project_id        = data.wxone_project.default.id
  subnets = [
    {
      name       = "example"
      ip_version = "IPv4"
      cidr       = "10.0.0.0/24"
    }
  ]

  # The platform assigns the IPv6 prefix. IPv6 can be added to an existing
  # network, but not removed again.
  ipv6 = true

  # true lets IPv6 connections from outside reach the network
  ipv6_inbound = false
}

output "ipv6_cidr" {
  value = wxone_network.example.ipv6_cidr
}
