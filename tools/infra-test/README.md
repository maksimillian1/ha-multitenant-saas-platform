# infra-test

Tests Terraform and our code that calls AWS against [AWS Emulator](https://github.com/aws/aws-emulator), a local emulator of the AWS APIs. No AWS account, no AWS credentials, no cost. CI runs it in `.github/workflows/infra-test.yml`.

```bash
tools/infra-test/run.sh
```

Needs Docker and Go. About 2 minutes. `INFRA_TEST_PORT` changes the emulator port (default 9297).

## What a run does

1. Builds the emulator image from the pinned RPM (`emulator/version.env`, checked against its SHA-256) and starts it.
2. `terraform test` on each module, with a mocked provider: the module's own rules (encryption, versioning, public access), no API calls.
3. `terraform apply` of `terraform/emulator`, which uses the modules, against the emulator.
4. `terraform plan -detailed-exitcode`: must show no changes. A change here means the provider reads back something other than it wrote.
5. Go tests (`*_test.go`) with the Terraform outputs. They act as the roles the modules create (`AssumeRole`), not as the emulator admin.
6. `terraform destroy`.

Any step that fails fails the run. Go tests that are skipped fail it too.

`run.sh <dir>` copies `<dir>` over a copy of this folder before the run. `tools/guardrailtest` uses it to show that the job fails on a failed apply, drift, a failed destroy, a skipped test and a writer role that can delete (fixtures in `tools/guardrailtest/testdata/infra-test`).

## What it covers, and what it does not

| Covered | Not covered: real AWS only |
| --- | --- |
| The AWS API accepts the Terraform: invalid policies, conflicting settings, wrong references and order | EKS, Karpenter, Spot, NLB: the emulator runs no containers or nodes |
| No drift right after apply | Load, throughput, restore time (QS-13) |
| Destroy works | Cost (QS-14): Cost Explorer is not implemented |
| A role can do what it needs, and is refused what it must not do, for S3, KMS and Secrets Manager | IAM as a security boundary: the emulator evaluates policies only in part |
| | Pods in kind: they can't reach the emulator over TLS |

Emulator fidelity per service is published with each release (`scores.json.gz` on the [releases page](https://github.com/aws/aws-emulator/releases)). The evaluation behind this tool: `prototype/aws-emulator/README.md`.

## Rules for tests

* **A "denied" test has a canary.** Before it checks that a role is refused, it shows that the emulator lets a role with the permission do the same call. Without that, a refusal can come from the emulator, not from our policy. SQS does not enforce IAM in the emulator at all.
* **The emulator is the only target.** The provider in `terraform/emulator` has `allowed_account_ids = ["000000000000"]`. Go tests stop if the caller's account is not `000000000000`. `run.sh` unsets the AWS credential variables, and Terraform runs in a container with an empty `HOME`. A first prototype once ran against a real account because its environment did not load.
* **New module:** add `modules/<name>/tests/*.tftest.hcl` with mocks, add it to `terraform/emulator/main.tf`, and add Go tests for what the code using it needs.

## Why the setup looks like this

* **Endpoint `https://aws-emulator.test:<port>`, mapped to 127.0.0.1 in the Terraform container's `/etc/hosts`.** The provider reads bucket tags through S3 Control, and the SDK puts the account ID in front of the host: `000000000000.aws-emulator.test`. With an IP endpoint that name is not a valid TLS server name, and the emulator drops the handshake. `s3control` must be in `endpoints {}` too.
* **`insecure = true` in the provider.** The emulator certificate covers only `localhost` and `127.0.0.1`. The endpoint is loopback inside the container, and the job holds no real credentials.
* **Terraform in a container sharing the emulator's network.** The `/etc/hosts` entry needs no sudo on the host, and the run is the same on macOS and in CI.
* **Go tests on the host with `127.0.0.1`.** The Go SDK needs no S3 Control prefix for these calls, so the CA bundle works without `insecure`.

## Upgrading the emulator

Versions: `https://downloads.aws.com/aws-emulator/packages/aws-emulator/LTS/versions.json`. Before raising `EMULATOR_VERSION`, compare the fidelity scores of the services we use (S3, KMS, IAM, STS, Secrets Manager) with the pinned version; upgrade only if none of them drops. Update both SHA-256 values in `emulator/version.env`.

The AWS provider is pinned by `.terraform.lock.hcl` in each root and module.
