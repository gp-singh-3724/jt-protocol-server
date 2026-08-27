# State backend

One bucket, holding the state of every other configuration in this repository.

```sh
terraform init && terraform apply
```

Applied once per AWS account, before anything else. The bucket name is
deterministic — `jt-tfstate-<account>-<region>` — so a backend block can name it
without anyone having to look it up.

## Why this is separate

A backend cannot live in the state it is the backend for. So this configuration
keeps **local** state, and that is acceptable here and nowhere else: it holds
one bucket, no secrets, and if it is lost the bucket can be adopted back with

```sh
terraform import aws_s3_bucket.state jt-tfstate-<account>-<region>
```

## What it turns on, and why

| | |
|---|---|
| **Versioning** | A truncated or corrupt write is recoverable only if the previous object survives. This is what "the state push went wrong" is for. |
| **Encryption** | State holds database passwords in cleartext. Encrypting at rest does not make that acceptable — it makes it survivable. |
| **Public access block** | State is a map of everything you run. |
| **TLS-only policy** | Those passwords move over this. |
| **90-day version expiry** | Every apply writes an object. Long enough to undo a mistake nobody noticed for a month; short enough that the bucket does not grow forever. |

No `force_destroy`, deliberately. State is the only record of what exists, and a
bucket that refuses to vanish under a stray `destroy` is the point.

## Locking

S3-native, via `use_lockfile = true` in each backend block. Terraform 1.10 added
it; before that this needed a DynamoDB table alongside the bucket. Nothing here
provisions one, and nothing needs to.
