# Issues a /29 of public addresses from the pool of the location and attaches a
# server to it with two of them.
resource "vcp_vstack_public_network" "example" {
  name          = "frontend-public"
  location_id   = "kz"
  prefix_length = 29
  description   = "Public addresses of the frontend"

  tags = ["production", "managed-by-terraform"]
}

locals {
  public_cidr = "${vcp_vstack_public_network.example.network_prefix}/${vcp_vstack_public_network.example.prefix_length}"
}

resource "vcp_server_network_attachment" "frontend" {
  server_id    = vcp_server.example.id
  network_id   = vcp_vstack_public_network.example.id
  ip_addresses = [cidrhost(local.public_cidr, 2), cidrhost(local.public_cidr, 3)]
}
