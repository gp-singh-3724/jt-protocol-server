# Deploying the pilot

Two commands, in this order. The first builds the infrastructure; the second
puts the platform on it.

```sh
cd deploy/terraform/pilot
cp terraform.tfvars.example terraform.tfvars    # then edit it
terraform init && terraform apply

cd ../../..
scripts/deploy-pilot.sh
```

`terraform apply` alone gives you a prepared but empty instance. That is
deliberate: there is no image in the registry until the first deploy pushes
one, and a service that fails on its first boot is a service somebody has to
remember to start later.

## What you must decide before applying

**`admin_cidrs`** has no default and the apply will not run without it.

It is the source ranges allowed to reach SSH, the API and the console — and
**neither the API nor the console has authentication of its own.** This list is
the only thing between the internet and live cabin video. Your office or home
address as a `/32`. Never `0.0.0.0/0`.

Everything else has a default worth keeping for a pilot.

## Secrets

The database and ClickHouse passwords live in SSM Parameter Store as
SecureString, and the instance fetches them at boot. They are deliberately not
rendered into user-data: user-data is readable by anything holding
`ec2:DescribeInstanceAttribute`, which the AWS-managed `ReadOnlyAccess` policy
grants, so a secret placed there is one read-only API call from anyone in the
account — no SSH, no Terraform state.

They are still in Terraform state, which is the next thing to fix; see below.

## Credentials

The Terraform provider reads `~/.aws/credentials` and `~/.aws/config`. If your
CLI authenticates some other way — `aws login`, SSO, a credential process — the
provider will report "no valid credential sources found" while `aws sts
get-caller-identity` works fine. Bridge it:

```sh
eval "$(aws configure export-credentials --format env)"
```

Do not run this with root account keys. Root credentials cannot be scoped or
easily revoked, and Terraform holds them for every resource it touches. Create
an IAM user or role with the permissions the pilot needs.

## State

State lives in S3, versioned, encrypted, and locked:

```
s3://jt-tfstate-<account>-ap-south-1/pilot/terraform.tfstate
```

Locking is S3-native (`use_lockfile`), added in Terraform 1.10. The older
arrangement needed a DynamoDB table alongside the bucket; this needs nothing
but the bucket. Two applies racing each other now fail loudly rather than
writing over one another — the second gets `Error acquiring the state lock`.

The bucket is created by `deploy/terraform/bootstrap`, applied once per
account:

```sh
cd deploy/terraform/bootstrap
terraform init && terraform apply
```

That configuration keeps **local** state, because a backend cannot live in the
state it is the backend for. It is acceptable there and nowhere else: it holds
one bucket, no secrets, and is reconstructible with `terraform import` in a
minute.

**State still holds the database password in cleartext.** Encryption at rest
does not change that — it makes it survivable. Treat read access to that bucket
as equivalent to read access to the database, and prefer
`terraform output -raw postgres_dsn` over opening the file.

Versioning is on and old versions expire after ninety days. Versioning is not
optional for state: a truncated write is recoverable only if the previous
object is still there, and "the push went wrong" is exactly what it is for.

## What the deploy script does## What the deploy script does

1. Runs `make test`. Nothing ships that does not pass.
2. Builds for **linux/arm64** — the instance is Graviton. On an Intel machine
   this needs buildx; the script refuses rather than pushing an image that
   fails with `exec format error` from inside a container, a long way from its
   cause.
3. Verifies the built image's architecture before pushing.
4. Pushes to ECR, tagged with the commit and as `latest`.
5. Restarts the service over SSM and prints what came up.

No SSH is required for any of it.

## What runs where

| | Where | Why |
|---|---|---|
| Postgres | RDS | The device registry and the command audit trail are the two things whose loss is unrecoverable |
| Evidence, snapshots, firmware | S3 | Survives the instance |
| ClickHouse, Kafka, Redis | On the instance | The pilot's cost argument, and its main risk |
| Gateway, media, ingest, worker, API, console | On the instance | |

Losing the instance loses the telemetry history and whatever Kafka had not yet
drained. It does not lose the device registry or the evidence. That trade is
what makes the pilot cost tens of dollars a month instead of hundreds; it is
not the production shape.

## Afterwards

```sh
terraform output device_endpoint     # program this into terminals
terraform output console_url
terraform output -raw postgres_dsn   # to provision devices
```

Devices must be provisioned before they can connect — see
[provisioning](provisioning.md). The gateway reads that table directly, so
adding a vehicle takes effect without a restart.

## Rolling back

`scripts/deploy-pilot.sh` tags every image with its commit, so a rollback is a
retag of the previous one:

```sh
aws ssm send-command --instance-ids "$(terraform output -raw instance_id)" \
  --document-name AWS-RunShellScript \
  --parameters 'commands=["docker tag <registry>:<previous-sha> <registry>:latest","systemctl restart jt.service"]'
```

This works because the systemd unit does **not** pull. A unit that pulled on
every start would fetch the broken `:latest` straight back from ECR and undo
the retag, which is a rollback that silently does nothing — the worst kind. The
deploy script pulls explicitly, when it means to.

The gateway drains sessions on restart, bounded at 30 seconds, and the systemd
unit allows 45 — so a rollback disconnects the fleet once rather than killing
the drain halfway and provoking a thundering herd.
