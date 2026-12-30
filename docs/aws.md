# A fleet at AWS

This was tried once at the real AWS, in December 2026, with the permissions, the image and the settings that are written here: [what it showed](design.md#the-first-try-at-aws).
It has not been in long use yet, so begin with a small `max_vms` and look at the EC2 console.

AWS works beside Google or instead of it. This page is about what is different at AWS; the GitHub App, the controller and the rest are in
[Setting up a fleet](setup.md). In all examples the fleet is called `example`, the account is `123456789012` and the region is `eu-central-1`.

## What it costs besides the VMs

Each VM has a public address and a disk, and AWS charges for both. The orders and reports of the VMs are small objects in S3, whose requests cost far
below a cent per VM and hour. The image is a snapshot, in each region in which you keep it. A VM that is gone leaves only
its schedule in EventBridge, which ends by itself at the time when it would have ended the VM: `max_age` and 6 hours after the start. It costs practically nothing.

## 1. Network and quota

In every region with VMs:

- A subnet in each zone that you want to use, all with the same tag `Name`, for example `ci`, and with a route to an internet gateway. The VMs get
  public addresses, because they reach the internet through them.
- A security group with the same name everywhere, for example `runner-fleet`, in the network of these subnets: **no incoming rule**, everything outgoing.
- A quota that fits `max_vms`. AWS counts vCPUs, separately for Spot (*All Standard Spot Instance Requests*) and on demand (*Running On-Demand
  Standard instances*). New accounts begin with very few. When the quota is used up, the fleet tries the next candidate.

An account for this alone is best, with a budget alert. The limits of runner-fleet do not replace it.

## 2. Bucket

One private bucket, in the region of most VMs: no public access, no versions, and a lifecycle rule that deletes everything after **14 days**
(not less than 8: the controller reads back what the VMs of the last days were). Its name must not contain dots.

## 3. Roles

Four of them, and no stored key. If you use Spot VMs, do this once for the account, because AWS does it by itself only in its console:

```bash
aws iam create-service-linked-role --aws-service-name spot.amazonaws.com
```

### Role of the VMs

`runner-fleet-vm`, with an instance profile of the same name. A VM reads its own orders and writes its own report, and nothing else:
`${aws:userid}` contains the id of the VM that asks. Jobs do not reach the keys of this role.

<details><summary>Trust and policy</summary>

```json
{
  "Version": "2012-10-17",
  "Statement": [{ "Effect": "Allow", "Principal": { "Service": "ec2.amazonaws.com" }, "Action": "sts:AssumeRole" }]
}
```

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::example-runner-fleet/example/mail/${aws:userid}/orders.json" },
    { "Effect": "Allow", "Action": "s3:PutObject", "Resource": "arn:aws:s3:::example-runner-fleet/example/mail/${aws:userid}/report.json" }
  ]
}
```

</details>

If you ever delete this role and create it again, start the controller again too: the new role has another id.

### Role of the schedules

`runner-fleet-schedule`. With it AWS itself ends a VM after its maximum run time, also when no controller runs.

<details><summary>Trust and policy</summary>

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow", "Principal": { "Service": "scheduler.amazonaws.com" }, "Action": "sts:AssumeRole",
    "Condition": { "StringEquals": { "aws:SourceAccount": "123456789012" } }
  }]
}
```

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow", "Action": "ec2:TerminateInstances", "Resource": "arn:aws:ec2:*:123456789012:instance/*",
    "Condition": { "StringEquals": { "aws:ResourceTag/runner-fleet": "example" } }
  }]
}
```

</details>

### Role of the controller

`runner-fleet-controller`. It creates VMs only with the tag of the fleet, from the fleet's image, and deletes only VMs with this tag.

<details><summary>Policy</summary>

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "Look", "Effect": "Allow", "Resource": "*",
      "Action": ["ec2:DescribeInstances", "ec2:DescribeImages", "ec2:DescribeSubnets", "ec2:DescribeSecurityGroups"]
    },
    {
      "Sid": "CreateWithTheTagOfTheFleet", "Effect": "Allow", "Action": "ec2:RunInstances",
      "Resource": ["arn:aws:ec2:*:123456789012:instance/*", "arn:aws:ec2:*:123456789012:volume/*"],
      "Condition": { "StringEquals": { "aws:RequestTag/runner-fleet": "example" } }
    },
    {
      "Sid": "FromTheImageOfTheFleet", "Effect": "Allow", "Action": "ec2:RunInstances", "Resource": "arn:aws:ec2:*::image/*",
      "Condition": { "StringEquals": { "aws:ResourceTag/runner-fleet-image": "runner-fleet" } }
    },
    {
      "Sid": "InTheNetworkOfTheFleet", "Effect": "Allow", "Action": "ec2:RunInstances",
      "Resource": [
        "arn:aws:ec2:*:123456789012:network-interface/*", "arn:aws:ec2:*:123456789012:subnet/*", "arn:aws:ec2:*:123456789012:security-group/*"
      ]
    },
    {
      "Sid": "TagWhatIsBeingCreated", "Effect": "Allow", "Action": "ec2:CreateTags",
      "Resource": ["arn:aws:ec2:*:123456789012:instance/*", "arn:aws:ec2:*:123456789012:volume/*"],
      "Condition": { "StringEquals": { "ec2:CreateAction": "RunInstances" } }
    },
    {
      "Sid": "Delete", "Effect": "Allow", "Action": "ec2:TerminateInstances", "Resource": "arn:aws:ec2:*:123456789012:instance/*",
      "Condition": { "StringEquals": { "aws:ResourceTag/runner-fleet": "example" } }
    },
    { "Sid": "LetAWSDelete", "Effect": "Allow", "Action": "scheduler:CreateSchedule", "Resource": "arn:aws:scheduler:*:123456789012:schedule/default/example-*" },
    {
      "Sid": "RoleOfTheVMs", "Effect": "Allow", "Action": "iam:PassRole", "Resource": "arn:aws:iam::123456789012:role/runner-fleet-vm",
      "Condition": { "StringEquals": { "iam:PassedToService": "ec2.amazonaws.com" } }
    },
    {
      "Sid": "RoleOfTheSchedules", "Effect": "Allow", "Action": "iam:PassRole", "Resource": "arn:aws:iam::123456789012:role/runner-fleet-schedule",
      "Condition": { "StringEquals": { "iam:PassedToService": "scheduler.amazonaws.com" } }
    },
    { "Sid": "IdOfTheRole", "Effect": "Allow", "Action": "iam:GetInstanceProfile", "Resource": "arn:aws:iam::123456789012:instance-profile/runner-fleet-vm" },
    { "Sid": "ListMail", "Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::example-runner-fleet" },
    {
      "Sid": "Mail", "Effect": "Allow", "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"],
      "Resource": "arn:aws:s3:::example-runner-fleet/example/*"
    }
  ]
}
```

</details>

If you let the fleet [choose VMs by their cost](cost.md), add `ec2:DescribeSpotPriceHistory` to the actions of `Look`. Without it the order of the configuration counts.

Do not limit `s3:ListBucket` to a prefix. S3 says that an object does not exist only to those who may list the whole bucket, and *forbidden* to everybody else.

**Who may take this role** depends on where the controller runs. It uses whatever AWS's own programs would find:

- **In Kubernetes, anywhere:** a web identity. Register the issuer of the cluster's service account tokens as an OpenID Connect provider in IAM, with the
  audience `sts.amazonaws.com`. AWS must be able to read `/.well-known/openid-configuration` and the keys of the issuer over the internet; both are
  public by nature and can be copies in a public place if the issuer of the cluster is set to that address. The trust policy:

  ```json
  {
    "Version": "2012-10-17",
    "Statement": [{
      "Effect": "Allow", "Action": "sts:AssumeRoleWithWebIdentity",
      "Principal": { "Federated": "arn:aws:iam::123456789012:oidc-provider/issuer.example.com" },
      "Condition": { "StringEquals": {
        "issuer.example.com:aud": "sts.amazonaws.com", "issuer.example.com:sub": "system:serviceaccount:ci:runner-fleet"
      } }
    }]
  }
  ```

  The pod needs a token for this audience, and two variables that say where it is and for which role:

  ```yaml
  env:
    - { name: AWS_ROLE_ARN, value: "arn:aws:iam::123456789012:role/runner-fleet-controller" }
    - { name: AWS_WEB_IDENTITY_TOKEN_FILE, value: /var/run/secrets/aws/token }
  volumeMounts:
    - { name: aws, mountPath: /var/run/secrets/aws, readOnly: true }
  # and in the pod:
  volumes:
    - name: aws
      projected: { sources: [{ serviceAccountToken: { audience: sts.amazonaws.com, path: token, expirationSeconds: 3600 } }] }
  ```

- **With an identity at Google,** such as a service account that belongs to the pod or the VM: AWS knows Google as an issuer, so nothing has to be registered.
  Google's metadata server gives out an identity token for the audience `sts.amazonaws.com`, and that is the web identity. The trust policy names
  the service account by its number (`uniqueId`), as `aud` too, because AWS takes that from the field `azp` of these tokens and calls the audience `oaud`:

  ```json
  {
    "Version": "2012-10-17",
    "Statement": [{
      "Effect": "Allow", "Action": "sts:AssumeRoleWithWebIdentity",
      "Principal": { "Federated": "accounts.google.com" },
      "Condition": { "StringEquals": {
        "accounts.google.com:oaud": "sts.amazonaws.com",
        "accounts.google.com:aud": "123456789012345678901", "accounts.google.com:sub": "123456789012345678901"
      } }
    }]
  }
  ```

  The token is valid for an hour, so a second container of the pod has to write it into a shared directory again and again. The two variables are
  the same as above. The controller need not wait for the first token.

  ```bash
  while true; do
    curl -sSf -H 'Metadata-Flavor: Google' -o /aws/new \
      'http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=sts.amazonaws.com&format=full' &&
      mv /aws/new /aws/token && sleep 1800 || sleep 5
  done
  ```

- **At AWS:** the role of the VM, the task or the pod.
- A stored key of a user works too, but it never ends, so avoid it.

## 4. VM image

```bash
images/vm/build-aws.sh eu-central-1 subnet-0123456789abcdef0
```

builds the image with your own account (the `aws` program, signed in). It creates one VM for about ten minutes, which costs some cents. The image has the
tag `runner-fleet-image=runner-fleet`; the controller takes the newest one with it. Build it again now and then, as [at Google](setup.md#2-vm-image). An image from before the end of December 2026 works, but the first job on each
new VM waits about half a minute longer: [why](design.md#the-first-try-at-aws).

Every region needs its own copy. The tag must come along:

```bash
aws ec2 copy-image --region eu-west-1 --source-region eu-central-1 --source-image-id ami-0123456789abcdef0 --name runner-fleet-1 --copy-image-tags
```

An old image costs money until you delete it: `aws ec2 deregister-image --delete-associated-snapshots --image-id ...`.

## 5. Configuration

```yaml
provider:
  aws:
    bucket: example-runner-fleet
    bucket_region: eu-central-1
    subnet: ci
    security_group: runner-fleet
    instance_profile: runner-fleet-vm
    schedule_role: arn:aws:iam::123456789012:role/runner-fleet-schedule

profiles:
  fleet:
    slots: 2
    job_memory: 6g
    vms:
      - - { type: m7i.xlarge, zone: eu-central-1a, spot: true }
        - { type: m7a.xlarge, zone: eu-central-1b, spot: true }
      - { type: m7i.xlarge, zone: eu-central-1a }
```

The zone says which cloud a VM belongs to: `eu-central-1a` is AWS, `europe-west1-b` is Google. With both under `provider`, the `vms` of one profile can mix
them, also within one group of which one is drawn. The limits count all VMs together.

**With both clouds, give each its own `max_vms`,** so that one can work while the other one does not answer:

```yaml
provider:
  google:
    max_vms: 8
  aws:
    max_vms: 4
limits:
  max_vms: 12
```

- It is the most VMs at once in that cloud, so it also helps to stay below a quota. The limit of the fleet still counts all of them together, and the two
  may add up to more than it.
- If a cloud does not answer when the controller starts, or the token for it is not there yet, nobody knows how many VMs it has. They are counted as many as its
  `max_vms` allows, and the other cloud gets the rest at once: with these numbers 8 VMs at Google without AWS, and 4 at AWS without Google. A part of
  `max_vm_hours_per_day` is kept for it too, here a third. As soon as the cloud answers, what it really has counts. Nothing has to be started again.
- Without it, or if nothing would be left for the others, the whole fleet waits at its start until every cloud has answered.
- The page says which cloud does not answer, why, and how many VMs are counted for it.

The token for AWS may come later than the controller, or be missing for a while: it is read again whenever it is needed.

- Only amd64 types, so none with a `g` after the number, such as `m7g`.
- A type with a local disk, such as `c6id` or `m6id`, uses it by itself for the images and containers of the jobs.
- `disk_type` is `gp3` unless you say something else.
- Zones have other letters in every account: your `eu-central-1a` is not the one of somebody else.

## Looking at it

```bash
aws ec2 describe-instances --region eu-central-1 --filters Name=tag:runner-fleet,Values=example Name=instance-state-name,Values=pending,running
```

To remove a fleet, stop the controller and terminate these VMs. Each of them also ends by its schedule, or 30 minutes after its last job.
