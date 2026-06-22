# GitHub Actions Setup

One-time setup to enable the CI/CD pipeline for the Hermes stack.

## Prerequisites

- AWS CLI v2 with `sso` profile configured (see project README)
- `gh` CLI authenticated
- A GitHub repo for this project (e.g. `victoraldir/personal-hermes`)

## 1. Create the GitHub OIDC provider (if not already present)

Fetch the current SHA1 thumbprint of GitHub's OIDC TLS certificate at setup time — GitHub rotates CAs, so a hardcoded thumbprint goes stale. Use both the leaf and the intermediate CA so the provider validates against either.

```bash
# Leaf cert thumbprint
LEAF=$(echo | openssl s_client -servername token.actions.githubusercontent.com \
  -connect token.actions.githubusercontent.com:443 2>/dev/null \
  | openssl x509 -noout -fingerprint -sha1 \
  | cut -d= -f2 | tr -d ':' | tr '[:upper:]' '[:lower:]')

# Intermediate CA thumbprint (signs the leaf)
INTERMEDIATE=$(openssl s_client -servername token.actions.githubusercontent.com \
  -connect token.actions.githubusercontent.com:443 -showcerts </dev/null 2>/dev/null \
  | awk 'BEGIN{n=0} /-----BEGIN CERTIFICATE-----/{n++} n==2' \
  | openssl x509 -noout -fingerprint -sha1 \
  | cut -d= -f2 | tr -d ':' | tr '[:upper:]' '[:lower:]')

aws iam create-open-id-connect-provider \
  --profile sso \
  --url https://token.actions.githubusercontent.com \
  --client-id-list sts.amazonaws.com \
  --thumbprint-list "$LEAF" "$INTERMEDIATE"
```

**If the OIDC provider already exists with a stale thumbprint**, update it instead of recreating:

```bash
aws iam update-open-id-connect-provider-thumbprint \
  --profile sso \
  --open-id-connect-provider-arn arn:aws:iam::300336075695:oidc-provider/token.actions.githubusercontent.com \
  --thumbprint-list "$LEAF" "$INTERMEDIATE"
```

## 2. Create the GitHub Actions deploy role

Save the trust policy to `/tmp/trust-policy.json`:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": {
        "Federated": "arn:aws:iam::300336075695:oidc-provider/token.actions.githubusercontent.com"
      },
      "Action": "sts:AssumeRole",
      "Condition": {
        "StringEquals": {
          "token.actions.githubusercontent.com:aud": "sts.amazonaws.com"
        },
        "StringLike": {
          "token.actions.githubusercontent.com:sub": "repo:victoraldir/personal-hermes:*"
        }
      }
    }
  ]
}
```

Create the role:

```bash
aws iam create-role \
  --profile sso \
  --role-name GitHubActions-Deploy \
  --assume-role-policy-document file:///tmp/trust-policy.json \
  --description "GitHub Actions deploy role for personal-hermes (sandbox)"
```

Save the scoped permissions to `/tmp/deploy-policy.json` (see `deploy-policy.json` in this directory for the full contents) and attach:

```bash
aws iam put-role-policy \
  --profile sso \
  --role-name GitHubActions-Deploy \
  --policy-name HermesCDKDeploy \
  --policy-document file:///tmp/deploy-policy.json
```

## 3. Bootstrap CDK in the target account (one-time per account/region)

```bash
cdk bootstrap --profile sso \
  aws://300336075695/eu-central-1
```

## 4. Configure the GitHub repo

### Create the `sandbox` environment

```bash
gh api --method PUT \
  -H "Accept: application/vnd.github+json" \
  /repos/victoraldir/personal-hermes/environments/sandbox
```

Add the environment as a deployment rule (recommended: no required reviewers for sandbox; the branch protection on `main` is the gate).

### (Optional) Add the AWS account ID as a repository variable

```bash
gh variable set AWS_ACCOUNT_ID --body "300336075695" --repo victoraldir/personal-hermes
```

## 5. Verify

Push a non-functional change to a branch and open a PR. The `test` job should run `go test` and `cdk synth`. Merge to `main` and the `deploy-sandbox` job should assume the role and run `cdk deploy`.

## Adding a `prod` environment later

1. Repeat steps 1-2 in the production AWS account
2. Add the `prod` environment in GitHub with required reviewers
3. Add a second `deploy-prod` job to `.github/workflows/deploy.yml` with the prod role ARN and a different `CDK_DEFAULT_ACCOUNT`
