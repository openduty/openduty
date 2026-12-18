terraform {
  required_version = ">= 1.5"
  required_providers {
    vultr = {
      source  = "vultr/vultr"
      version = "~> 2.0"
    }
  }
}

variable "ssh_key_id" {
  type = string
}

variable "firewall_group_id" {
  description = "Existing group allowing SSH only from the operator and coordinator"
  type        = string
}

variable "os_id" {
  description = "Debian amd64 image ID available in each selected region"
  type        = number
}

variable "plan" {
  description = "Small amd64 instance plan available in each selected region"
  type        = string
}

variable "regions" {
  type = map(string)
  default = {
    fra-1 = "fra"
    ewr-1 = "ewr"
    sin-1 = "sgp"
  }
}

resource "vultr_instance" "probe" {
  for_each          = var.regions
  label             = "openduty-probe-${each.key}"
  region            = each.value
  plan              = var.plan
  os_id             = var.os_id
  ssh_key_ids       = [var.ssh_key_id]
  firewall_group_id = var.firewall_group_id
}

output "ssh_hosts" {
  value = { for id, vm in vultr_instance.probe : id => vm.main_ip }
}
