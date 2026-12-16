# In Civo an object store is one S3 bucket; its name is the bucket name.
# Each bucket has its own credential so that the application's key cannot read
# or delete backups.

resource "civo_object_store_credential" "documents" {
  name   = "${var.name}-documents"
  region = var.region
}

# Uploaded documents. The gateway presigns uploads to it and the ingest
# service reads from it.
resource "civo_object_store" "documents" {
  name          = "${var.name}-documents"
  region        = var.region
  max_size_gb   = var.documents_bucket_size_gb
  access_key_id = civo_object_store_credential.documents.access_key_id

  lifecycle {
    prevent_destroy = true
  }
}

resource "civo_object_store_credential" "backups" {
  name   = "${var.name}-backups"
  region = var.region
}

# CloudNativePG base backups and WAL archive (Keycloak's database) and the
# Dapr Scheduler's etcd snapshots, under separate key prefixes.
resource "civo_object_store" "backups" {
  name          = "${var.name}-backups"
  region        = var.region
  max_size_gb   = var.backups_bucket_size_gb
  access_key_id = civo_object_store_credential.backups.access_key_id

  lifecycle {
    prevent_destroy = true
  }
}
