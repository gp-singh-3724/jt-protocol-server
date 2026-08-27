variable "region" {
  description = "India data residency is a product requirement, not a preference. See CLAUDE.md invariant 9 (DPDP Act)."
  type        = string
  default     = "ap-south-1"

  validation {
    condition     = startswith(var.region, "ap-south-")
    error_message = "Vehicle tracks and cabin video must stay in an India region."
  }
}

variable "env" {
  type    = string
  default = "pilot"
}

variable "admin_cidrs" {
  description = "Source ranges allowed to reach SSH, the API and the console. Your office or home IP as a /32 — never 0.0.0.0/0, because neither surface has authentication yet."
  type        = list(string)
}

variable "instance_type" {
  description = "Graviton. t4g.large (2 vCPU/8 GiB) carries the pilot's 1,000 devices alongside Kafka, ClickHouse and Redis on the same box. Step to t4g.xlarge before a load run, not after."
  type        = string
  default     = "t4g.large"
}

variable "root_volume_gb" {
  description = "ClickHouse and the wire log dominate this, not the images."
  type        = number
  default     = 100
}

variable "ssh_public_key" {
  description = "Contents of your public key. Empty disables SSH entirely and leaves SSM as the only way in."
  type        = string
  default     = ""
}

variable "enable_rds" {
  description = "Postgres holds the device registry and the command audit trail — the two things whose loss is unrecoverable. Set false to run it on the instance and save ~USD 15/mo, accepting that a terminated instance takes the registry with it."
  type        = bool
  default     = true
}

variable "db_instance_class" {
  type    = string
  default = "db.t4g.micro"
}

variable "snapshot_retention_days" {
  description = "Active-safety evidence. The vendor requirement PDFs do not state a retention period; confirm before a customer does."
  type        = number
  default     = 90
}

variable "force_destroy_blobs" {
  description = <<-DESC
    Allow `terraform destroy` to delete the evidence bucket and everything in
    it. False in anything real: active-safety attachments are the record of
    what a vehicle was doing when an alarm fired, and a bucket that refuses to
    disappear with a stray destroy is a feature. True for a throwaway pilot
    that must not keep billing.
  DESC
  type        = bool
  default     = false
}
