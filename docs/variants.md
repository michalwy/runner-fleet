# Variants: a cheap fleet and a fast one

A profile can have several variants, and one of them is active. You switch between them on the [status page](watching.md), for ever or
for some hours. Workflows do not notice: the label in `runs-on` stays the name of the profile.

```yaml
profiles:
  fleet:
    idle_timeout: 5m
    default_variant: cheap       # active if nobody chose another one
    variants:
      cheap:
        slots: 2
        job_memory: 6g
        vms:
          - { type: e2-standard-4, zone: europe-west1-b, spot: true }
      fast:
        slots: 2
        job_memory: 6g
        vms:
          - { type: n4d-standard-4, zone: europe-west1-b, spot: true, disk_type: hyperdisk-balanced }
choices:                         # where the choice is kept
  kubernetes: { config_map: runner-fleet-choices }
status:
  listen: ":8080"
  password_file: /run/secrets/switch-password
```

- `slots`, `job_memory`, `docker_memory`, `vms`, `soft_max_vms` and `soft_max_wait` belong to a variant, everything else to the profile.
- One entry of `vms` can have its own `slots`, `job_memory` and `docker_memory`: [VMs of different sizes](setup.md#6-several-kinds-of-vms).
- A variant can [choose its VMs by cost or by speed](cost.md) (`choose_by`) instead of by their order.
- **A switch counts for new VMs.** A VM of another variant gets no new job, finishes those that it has, and goes. If you switch back
  before that, it is used again.
- **The hard limits stay the same** and count the VMs of all variants together. At `max_vms` the first VM of the new variant has to wait until
  an old one is gone.
- **The soft limit is for each variant by itself.** `soft_max_vms` and `soft_max_wait` below `limits` are for all of them, and a variant can have its own.
  After a switch, the VMs of the variant before do not count for that of the new one.
- The page only chooses. New variants and changes come with the configuration, where they can be reviewed.

## The password

Whoever switches has to sign in with the password. The browser then stays signed in for 7 days, also when the controller restarts or is updated. The same login lets
people [change settings](settings.md), and with [`login_to_read`](watching.md#the-login) nobody can look at the pages without it.

- The password is in a file of its own, at least 12 characters long. Take a random one, for example from `openssl rand -base64 24`. Without `password_file` the page only reads.
- After a wrong password nobody can sign in for two seconds. Whoever is signed in does not notice. The log says from where somebody signed in or tried to.
- "Sign out" is at the top right of the page and makes this browser forget the login. **A new password ends all logins**, of every browser. The controller reads the file at its start.

The page has no encryption, so whoever can listen on your network sees the password and the login. If others can, put a proxy with TLS in front of it.

## Where the choice is kept

Exactly one of these:

- **`kubernetes: { config_map: <name> }`**, in the namespace of the controller. It survives when the pod moves to another machine.
- **`file: { path: <path> }`**, for a controller that always runs on the same machine. The directory must be writable, and must not
  be lost with the container.

The controller reads the place every minute. So a choice can also be written by hand, as `fast` or `fast until 2026-12-01T18:00:00Z`:

```bash
kubectl patch configmap runner-fleet-choices --patch '{"data": {"fleet": "fast"}}'
```

A name that the configuration does not have does not count, and the page says so. While the place does not answer, the last known choice
stays; right after a start it is the default variant, and no VM goes because of its variant.

### Permissions in Kubernetes

Create the ConfigMap yourself, empty, and allow the controller to change only this one:

```yaml
apiVersion: v1
kind: ConfigMap
metadata: { name: runner-fleet-choices }
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: { name: runner-fleet }
rules:
  - apiGroups: [""]
    resources: [configmaps]
    resourceNames: [runner-fleet-choices]
    verbs: [get, update]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: { name: runner-fleet }
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: Role, name: runner-fleet }
subjects:
  - { kind: ServiceAccount, name: runner-fleet }
```

**If a tool deploys your cluster from a repository and takes back other changes, exclude the `data` of this ConfigMap**, or every switch is
undone. The configuration itself stays in a ConfigMap or file of its own, which the controller only reads.
