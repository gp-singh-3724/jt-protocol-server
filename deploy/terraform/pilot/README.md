# Pilot infrastructure

One instance, one database, one bucket, in `ap-south-1`. Sized for the pilot
scenario in `docs/03-capacity/assumptions.yaml` — 1,000 devices, 2% video
concurrency.

This is deliberately not the production shape. The platform decision is EKS for
the control plane with a relocatable media relay, because egress dominates every
other cost by 20–50× once video concurrency is real. That shape costs roughly
USD 400–600/month sitting idle, and until a terminal is on a bench answering the
identity question in `docs/02-protocol/jt1078/device-identity.md`, there is
nothing for it to carry.

## What it creates

| | |
|---|---|
| VPC | `10.20.0.0/16`, two subnets because RDS insists, one internet gateway |
| EC2 | `t4g.large` Graviton, Amazon Linux 2023, Docker and Compose via user-data |
| Elastic IP | **the platform address terminals are provisioned with** |
| RDS | Postgres 16 `db.t4g.micro`, private, 7-day backups |
| S3 | snapshots and active-safety attachments, encrypted, lifecycle-expired |
| IAM | instance role for the bucket, plus SSM so SSH is optional |

Kafka, ClickHouse and Redis run on the instance under Compose. They are the
first things to move off it.

## Cost

Roughly **USD 70–80/month** at rest: instance ~49, RDS ~15, storage and the
Elastic IP the remainder. Egress is negligible until live video is real —
at which point read `docs/03-capacity/egress-economics.md` before scaling
anything.

Set `enable_rds = false` to save ~15/month and lose the device registry with
the instance.

## Use

```sh
cp terraform.tfvars.example terraform.tfvars   # set admin_cidrs
terraform init
terraform plan
terraform apply
```

`terraform output device_endpoint` gives the address to program into terminals.

## Two things that bite

**The Elastic IP is load-bearing.** Terminals carry the platform address in
their configuration. Changing it means reconfiguring every deployed device over
SMS or by hand. Do not replace this resource casually.

**The API and console have no authentication.** `docs/04-operations/security.md`
says both expect an identity-aware proxy in front, and none exists yet. Until
one does, `admin_cidrs` is the only thing standing between the internet and a
fleet's live cabin video. Keep it to single addresses.

## Before this carries anything real

- Remote state. Local state means one operator and no locking; the backend
  block is the only change needed.
- `skip_final_snapshot` and `deletion_protection` on the database are set for a
  pilot you expect to destroy. Invert both.
- TLS. Everything above is plain HTTP behind an address list.
- Confirm the evidence retention period in `snapshot_retention_days`. The
  vendor requirement PDFs do not state one.

## Tearing it down

```sh
terraform destroy
```

The evidence bucket refuses to disappear with objects in it unless
`force_destroy_blobs = true`. That default is deliberate: active-safety
attachments are the record of what a vehicle was doing when an alarm fired, and
a stray `destroy` should not be able to take them. Set it for a throwaway pilot
that must not keep billing; never on anything real.

After destroying, confirm nothing survived — a failed destroy leaves resources
running and billing while Terraform no longer tracks them:

```sh
aws ec2 describe-instances --region ap-south-1 \
  --filters "Name=tag:Name,Values=jt-*" "Name=instance-state-name,Values=running" \
  --query 'Reservations[].Instances[].InstanceId'
aws rds describe-db-instances --region ap-south-1 --query 'DBInstances[].DBInstanceIdentifier'
aws ec2 describe-addresses --region ap-south-1 --query 'Addresses[].PublicIp'
```

An unassociated Elastic IP bills more than an associated one, so it is the
easiest thing to leave behind and the most annoying.
