terraform {
  # 1.10 is the first release whose S3 backend can lock state with a lock
  # object (use_lockfile) instead of DynamoDB, which Civo does not offer.
  required_version = ">= 1.10.0, < 2.0.0"

  required_providers {
    civo = {
      source  = "civo/civo"
      version = "~> 1.5.0"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "~> 3.3"
    }
  }

  # Remote state in a Civo Object Store (S3-compatible). Backend blocks cannot
  # use variables, so this is an example to copy, fill in and uncomment once
  # the state bucket exists. See "State" in README.md for the bootstrap order.
  #
  # Credentials come from AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY (the state
  # bucket's object store credential), never from this file.
  #
  # backend "s3" {
  #   bucket = "durable-ai-tfstate"
  #   key    = "civo/prod/terraform.tfstate"
  #   region = "LON1"
  #
  #   endpoints = {
  #     s3 = "https://objectstore.lon1.civo.com"
  #   }
  #
  #   # Not AWS: skip the AWS-only account, region and metadata lookups.
  #   skip_credentials_validation = true
  #   skip_requesting_account_id  = true
  #   skip_metadata_api_check     = true
  #   skip_region_validation      = true
  #   skip_s3_checksum            = true
  #   use_path_style              = true
  #
  #   # State locking with a lock object next to the state. It relies on
  #   # conditional writes; confirm the object store honours them (README.md,
  #   # "State") before trusting it with concurrent applies.
  #   use_lockfile = true
  # }
}
