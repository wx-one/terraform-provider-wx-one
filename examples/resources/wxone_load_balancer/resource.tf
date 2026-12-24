data "wxone_project" "default" {
  name = "default"
}

variable "subnet_id" {}
variable "flavor_id" {}
variable "image_id" {}
variable "ssh_key_id" {}

resource "wxone_floatingIP" "web" {
  project_id = data.wxone_project.default.id
}

resource "wxone_instance" "web" {
  count = 2

  project_id        = data.wxone_project.default.id
  name              = "web-${count.index}"
  subnet_id         = var.subnet_id
  flavor_id         = var.flavor_id
  image_id          = var.image_id
  ssh_keys          = [var.ssh_key_id]
  availability_zone = "wx_dus_1"

  additional = {
    user_data = {
      # The instance takes the floating IP of the load balancer as its own
      # address, on the loopback interface and without announcing it.
      content = jsonencode({
        write_files = [
          {
            path    = "/etc/sysctl.d/90-load-balancer.conf"
            content = <<-EOT
              net.ipv4.conf.all.arp_ignore = 1
              net.ipv4.conf.all.arp_announce = 2
            EOT
          },
          {
            path    = "/etc/systemd/system/load-balancer-address.service"
            content = <<-EOT
              [Unit]
              Description=Address of the load balancer
              After=network.target

              [Service]
              Type=oneshot
              RemainAfterExit=yes
              ExecStart=/bin/sh -c 'ip address replace ${wxone_floatingIP.web.ip}/32 dev lo'

              [Install]
              WantedBy=multi-user.target
            EOT
          },
        ]
        runcmd = [
          "sysctl --system",
          "systemctl enable --now load-balancer-address.service",
        ]
      })
    }
  }

  lifecycle {
    create_before_destroy = true
  }
}

resource "wxone_load_balancer" "web" {
  project_id     = data.wxone_project.default.id
  name           = "web"
  floating_ip_id = wxone_floatingIP.web.id
  ports          = [80, 443]

  members = [
    { vm_id = wxone_instance.web[0].id },
    { vm_id = wxone_instance.web[1].id, weight = 200 },
  ]

  # a TCP connection to the first port without this block
  health_check = {
    protocol = "http"
    port     = 80
    path     = "/healthz"
    expect   = 200
  }
}
