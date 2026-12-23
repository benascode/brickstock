variable "node" {
  description = "Proxmox VE node"
  type        = string
}

variable "vm_id" {
  description = "Number of the machine"
  type        = number
}

variable "name" {
  description = "Name of the machine"
  type        = string
  default     = "brickstock"
}

variable "pool" {
  description = "Resource pool, so that the API token needs no other rights"
  type        = string
  default     = null
}

variable "protection" {
  description = "Refuse to delete the machine and its disks"
  type        = bool
  default     = true
}

variable "address" {
  description = "Address with prefix length, for example 192.0.2.10/24"
  type        = string

  validation {
    condition     = can(cidrhost(var.address, 0))
    error_message = "Write the address with its prefix length, for example 192.0.2.10/24."
  }
}

variable "gateway" {
  description = "Router, also used for DNS"
  type        = string
}

variable "ssh_public_key" {
  description = "Public SSH key for the user debian"
  type        = string
}

variable "image" {
  description = "Debian 13 cloud image (genericcloud, qcow2) in a storage with the content type import"
  type        = string
  default     = "local:import/debian-13-genericcloud-amd64.qcow2"
}

variable "storage" {
  description = "Storage for the disks"
  type        = string
  default     = "local-lvm"
}

variable "bridge" {
  description = "Network bridge"
  type        = string
  default     = "vmbr0"
}

variable "cores" {
  description = "CPU cores"
  type        = number
  default     = 1
}

variable "memory" {
  description = "Memory in MB"
  type        = number
  default     = 1024
}

variable "disk_size" {
  description = "Size of the system disk in GB"
  type        = number
  default     = 16
}

variable "backup_disk_size" {
  description = "Size of the backup disk in GB"
  type        = number
  default     = 8
}
