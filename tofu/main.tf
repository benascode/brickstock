# The virtual machine for brickstock on Proxmox VE. Ansible does the rest.
terraform {
  required_version = ">= 1.13.0, < 2.0.0"

  required_providers {
    proxmox = {
      source  = "bpg/proxmox"
      version = "0.127.0"
    }
  }
}

# Endpoint and token: PROXMOX_VE_ENDPOINT and PROXMOX_VE_API_TOKEN.
provider "proxmox" {}

resource "proxmox_virtual_environment_vm" "brickstock" {
  name          = var.name
  description   = "Brickstock (Docker), see github.com/benascode/brickstock"
  node_name     = var.node
  vm_id         = var.vm_id
  pool_id       = var.pool
  on_boot       = true
  protection    = var.protection
  scsi_hardware = "virtio-scsi-single"
  boot_order    = ["scsi0"]

  # Ansible installs the agent, so do not wait for it.
  agent {
    enabled = true
    timeout = "1s"
  }

  cpu {
    cores = var.cores
    type  = "x86-64-v2-AES"
  }

  memory {
    dedicated = var.memory
  }

  disk {
    datastore_id = var.storage
    interface    = "scsi0"
    import_from  = var.image
    size         = var.disk_size
    discard      = "on"
    iothread     = true
    ssd          = true
  }

  # For backups, until they go to another device.
  disk {
    datastore_id = var.storage
    interface    = "scsi1"
    size         = var.backup_disk_size
    serial       = "backup"
    discard      = "on"
    iothread     = true
    ssd          = true
  }

  network_device {
    bridge = var.bridge
  }

  # Resets the machine when it freezes.
  watchdog {
    enabled = true
    model   = "i6300esb"
    action  = "reset"
  }

  operating_system {
    type = "l26"
  }

  serial_device {}

  vga {
    type = "serial0"
  }

  initialization {
    datastore_id = var.storage
    interface    = "ide2"

    dns {
      servers = [var.gateway]
    }

    ip_config {
      ipv4 {
        address = var.address
        gateway = var.gateway
      }
    }

    user_account {
      username = "debian"
      keys     = [trimspace(var.ssh_public_key)]
    }
  }

  lifecycle {
    # Only for a new machine: a newer image must not replace a running one.
    # The provider does not read the pool back.
    ignore_changes = [disk[0].import_from, pool_id]
  }
}

output "address" {
  description = "Address of the machine for the Ansible inventory"
  value       = split("/", var.address)[0]
}
