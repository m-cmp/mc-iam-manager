[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager.svg?type=shield)](https://app.fossa.com/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager?ref=badge_shield)
[![GitHub go.mod Go version](https://img.shields.io/github/go-mod/go-version/m-cmp/mc-iam-manager?label=go.mod)](https://github.com/m-cmp/mc-iam-manager/blob/master/go.mod)
[![GoDoc](https://godoc.org/github.com/m-cmp/mc-iam-manager?status.svg)](https://pkg.go.dev/github.com/m-cmp/mc-iam-manager@master)
[![Release Version](https://img.shields.io/github/v/release/m-cmp/mc-iam-manager)](https://github.com/m-cmp/mc-iam-manager/releases)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://github.com/m-cmp/mc-iam-manager/blob/master/LICENSE)

[M-CMP IAM Manager docs](https://m-cmp.github.io/mc-iam-manager/)

# M-CMP IAM Manager

This repository provides a multi-cloud IAM management framework as a subsystem of the [M-CMP platform](https://github.com/m-cmp/docs/tree/main) for deploying and managing multi-cloud infrastructure.

## Table of Contents

- [Overview](#overview)
- [Key Features](#key-features)
- [System Architecture](#system-architecture)
- [Quick Start](#quick-start)
- [Installation and Configuration](#installation-and-configuration)
- [Menu Management](#menu-management)
- [API Documentation](#api-documentation)
- [CSP Policy Management](#csp-policy-management)
- [Temporary Credentials and Region](#temporary-credentials-and-region)
- [AWS SAML-only Accounts](#aws-saml-only-accounts)
- [Contributing](#contributing)
- [License](#license)

## Overview

M-CMP IAM Manager provides an integrated authorization and access control framework for multi-cloud environments. It offers platform account/role management, integrated management of cloud account/access control information, and workspace management functionality to support security policy decision-making, establishment, and enforcement for existing multi-cloud services.

### Key Characteristics

- **Multi-cloud Support**: Integrated management of various CSPs including AWS, GCP, Alibaba Cloud, Tencent Cloud, NCP, NHN, KT Cloud, and OpenStack
- **RBAC-based Access Control**: Role-based granular permission management
- **Centralized Management**: Single platform control for all cloud resource access
- **Temporary Credentials**: JWT-based secure temporary access token issuance

## Key Features

### 🏢 **Enterprise Multi-cloud Environment Management**
- **Multi-CSP Integration**: Unified management of IAM across multiple cloud service providers including AWS, GCP, Alibaba Cloud, Tencent Cloud, NCP, NHN, KT Cloud, and OpenStack
- **Centralized Permission Control**: Manage access permissions for all cloud resources from a single platform
- **RBAC (Role-based Access Control)**: Granular permission management based on user roles
- **Temporary Credentials**: JWT-based secure temporary access token issuance

## System Architecture

```
Internet
    |
    v
[Nginx Reverse Proxy] (Port 80/443)
    |
    +---> [IAM Manager] (Port 5000)
    |
    +---> [Keycloak] (Port 8080)
    |
    +---> [PostgreSQL] (Port 5432)
```

### Components

- **Nginx**: Reverse proxy, SSL termination, static file serving
- **IAM Manager**: Main application (Echo Framework)
- **Keycloak**: Authentication and authorization management
- **PostgreSQL**: Database
- **Certbot**: SSL certificate issuance (prod mode); renewal runs twice daily via cron (`scripts/renew-cert.sh`)

## Quick Start
  [mc-admin-cli](https://github.com/m-cmp/mc-admin-cli/blob/main/README.md) contains mc-iam-manager.

### Prerequisites

- **Operating System**: Ubuntu 22.04 (tested)
- **Network**: External access capability (HTTPS-443, HTTP-80, SSH-ANY)
- **Docker**: Docker 24+ and Docker Compose v2
- **Database**: PostgreSQL
- **Domain**: Domain for SSL certificate issuance (production environment)
- **Email**: Email address for SSL certificate issuance

### Installation Steps

#### Step 1: Clone Source

```bash
git clone https://github.com/m-cmp/mc-iam-manager <YourFolderName>
cd <YourFolderName>
```

#### Step 2: Environment Configuration

```bash
# Copy environment configuration file
cp .env_sample .env

# Edit environment variables
nano .env
```

**Key Configuration Items:**
- `MC_IAM_MANAGER_EXTERNAL_DOMAIN`: Domain name (e.g., mciam.m-cmp.org)
- `MC_IAM_MANAGER_CERT_EMAIL`: Email for SSL certificate issuance
- `MC_IAM_MANAGER_PORT`: Application port (default: 5000)
- `MC_IAM_MANAGER_KEYCLOAK_ADMIN`: Keycloak administrator account
- `MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD`: Keycloak administrator password

#### Step 3: Certificate Configuration

**Development Environment (Self-signed Certificate):**
- [Self-signed Certificate Issuance Guide](https://github.com/m-cmp/mc-iam-manager/wiki/%EC%9E%90%EC%B2%B4-%EC%9D%B8%EC%A6%9D%EC%84%9C-%EB%B0%9C%EA%B8%89)

**Production Environment (CA Certificate):**
- [CA Certificate Issuance Guide](https://github.com/m-cmp/mc-iam-manager/wiki/CA-%EC%9D%B8%EC%A6%9D%EC%84%9C-%EB%B0%9C%EA%B8%89)

#### Step 4: System Deployment

**Full System Deployment (Recommended):**
```bash
sudo docker compose -f docker-compose.yaml up -d
```

**With SSL Certificate (Production):**
```bash
sudo docker compose -f docker-compose.yaml -f docker-compose.cert.yaml up -d
```

**Direct Source Code Execution:**
```bash
cd ./src
go run main.go
```

### Docker Deployment with Local Build

The `mc-iam-manager` service is configured to use the local `Dockerfile.mciammanager` for building the container image.

#### Build Configuration

In `docker-compose.yaml`, the service is configured as:

```yaml
mc-iam-manager:
  build:
    context: .
    dockerfile: Dockerfile.mciammanager
  image: cloudbaristaorg/mc-iam-manager:edge
```

#### Deployment Options

**1. Build and Run mc-iam-manager:**
```bash
# Build from local Dockerfile and start
docker-compose up --build mc-iam-manager

# Run in background
docker-compose up --build -d mc-iam-manager
```

**2. Run All Services:**
```bash
# Build and start all services
docker-compose up --build -d
```

**3. Rebuild from Scratch:**
```bash
# Force rebuild without cache
docker-compose build --no-cache mc-iam-manager
docker-compose up -d mc-iam-manager
```

**4. Run with Dependencies Only:**
```bash
# Start mc-iam-manager with required services
docker-compose up -d mc-iam-manager-db mc-iam-manager-kc mc-iam-manager
```

#### Service Dependencies

The `mc-iam-manager` service requires:
- `mc-iam-manager-db` (PostgreSQL database)
- `mc-iam-manager-kc` (Keycloak for authentication)

These dependencies are automatically started when you run `mc-iam-manager`.

#### Image Management

```bash
# Pull latest images (if using pre-built images)
docker-compose pull

# List Docker images
docker images | grep mc-iam-manager

# Remove old images
docker rmi cloudbaristaorg/mc-iam-manager:edge
```

#### Step 5: Operation Verification

```bash
curl https://<your domain or localhost>:<port>/readyz
```

## Installation and Configuration

### Initial Setup

#### 1. Authentication Configuration

**Production Environment (Domain and CA Certificate):**
```bash
./asset/setup/0_preset_prod.sh
```

**Development Environment (localhost and Self-signed Certificate):**
```bash
./asset/setup/0_preset_dev.sh
```

#### 2. Basic Configuration

**Automatic Setup (Recommended):**
```bash
./asset/setup/1_setup_auto.sh
```

**Manual Setup:**
```bash
./asset/setup/1_setup_manual.sh
```

### Configuration Steps

1. **Platform and Administrator Initialization**
   - Create Keycloak Realm
   - Create Keycloak Client
   - Create and register default roles
   - Create default workspace
   - Load menus (`menu.yaml`) and role-menu seed (`permission.yaml`) — see [Menu Management](#menu-management)
   - Create platform administrator user

2. **API Resource Configuration**
   - Initialize API resource data
   - Configure cloud resource data
   - Map API-cloud resources

3. **CSP Role Configuration**
   - Initialize CSP roles
   - Map master roles-CSP roles
   - Attach CSP policies to CSP roles — see [CSP Policy Management](#csp-policy-management)

### CSP IDP Configuration (Production Environment)

1. **CSP Console Configuration**
   - Add IDP configuration in IAM menu
   - Add IAM roles (prefix: `mciam-`). IAM Manager creates and maps `mciam-<role>`; roles named `mciam_*` are not managed by IAM Manager
   - Configure role permissions
   - Configure Trust Relation settings

2. **MC-IAM-Manager Configuration**
   - Add CSP roles
   - Configure role mapping


## Menu Management

Seed and runtime role-menu mapping for the platform console.

### Seed files (`asset/menu/`)

- `menu.yaml` — menu tree (ids, parents, paths, menu resources). This is a **fallback / download cache**, not the source of truth: the platform-wide canonical menu catalog is mc-web-console's `conf/webconsole_menu_resources.yaml`. In an mc-admin-cli deployment a copy of that file is mounted into this container and `MC_WEB_CONSOLE_MENUYAML` points at the mounted path; when the env holds a URL instead, `initial-menus` downloads it and overwrites this local copy as a side effect.
- `permission.yaml` — role-centric seed: `permissions → role → menus | operations | csps` (`operations` / `csps` reserved). Menu ids it references must exist in the DB; unknown ids are skipped and reported (`missingPermissionMenuIDs`).
- `MC_WEB_CONSOLE_MENU_PERMISSIONS` — path or YAML URL to the permission seed (samples default to `asset/menu/permission.yaml`). Extension must be `.yaml` / `.yml`. The old CSV URL is no longer the seed source.
- `MC_WEB_CONSOLE_MENUYAML` (optional) — menu tree YAML: a local path (read as-is, relative to the working directory) or a remote URL

### Seed once, then edit the DB

Menus and role-menu mappings are seeded from yaml **once, at first install**. After that the DB is the source of truth — change menus via `/api/menus` (or the console's Menus screen) and mappings via `/api/menus/platform-roles`. Re-running the seed does not overwrite those edits:

- `POST /api/setup/initial-menus` — seeds from `MC_WEB_CONSOLE_MENUYAML` (or local `filePath`). If the DB already has menus (other than `home`) the call **skips** and returns `200 {skipped: true, existingMenuCount}`, so re-running the install scripts is idempotent. Pass `?force=true` to overwrite from yaml anyway; the current role-menu mappings are saved to `asset/menu/backups/` first (`backupPath` in the response). Chains into the permission seed; response also carries `permissionsWarning`, `orphanMenusDetected` (DB ids absent from the yaml — not deleted) and `missingPermissionMenuIDs`.
- `POST /api/setup/initial-menus2` — same guard/force semantics, but accepts the menu YAML directly as the request body (no download step, no permission chaining) — useful for trying unmerged/local changes.
- `GET /api/setup/initial-role-menu-permission-yaml` — seed mappings from `permission.yaml` (also runs inside `POST /api/initial-admin`). **Additive**: existing mappings are kept, but any mapping removed at runtime that is still in the yaml comes back. Reports `missingPermissionMenuIDs`.
- `GET /api/setup/initial-role-menu-permission` — **Removed**; this CSV route no longer exists. Use `initial-role-menu-permission-yaml`
- Setup scripts (`conf/mc-iam-manager/1_setup_auto.sh`): after menus, Step 4-1 calls the YAML seed without `filePath` (server resolves env / local asset)

### Runtime change safety

- Before changing role-menu mappings: `GET /api/setup/backup-role-permissions?save=true`
- Restore: `POST /api/setup/restore-role-permissions?mode=additive|replace-role`
- Detail: [`docs/ROLE-PERMISSION-BACKUP-USAGE.md`](docs/ROLE-PERMISSION-BACKUP-USAGE.md)
- Day-to-day: `POST` / `DELETE` `/api/menus/platform-roles` for individual mappings

Distinguish: `permission.yaml` is the desired seed template; `role-permission-backup` is an actual DB snapshot.

### Demo RBAC (optional, not part of onboarding)

`scripts/demo/setup-demo-rbac.sh` provisions 15 role slots (5 modules × 3 tiers: viewer/operator/admin) — 13 of them genuinely new, and 2 (`billviewer`/`billadmin`) reusing the matching base roles below (see [Role Management](#role-management)) instead of duplicating them. It applies their menu mappings from `asset/menu/backups/role-permission-backup-demo-rbac.yaml` via `POST /api/setup/restore-role-permissions?mode=additive`. It is a separate, manual, idempotent script — no install script calls it automatically. See the script header comment for usage.

## Operations Management

### Log Monitoring

```bash
# Check specific service logs
sudo docker compose logs [service-name]

# Real-time log monitoring
sudo docker compose logs -f [service-name]
```

### Backup

```bash
# PostgreSQL data backup
sudo docker exec <mc-iam-manager-db service name> pg_dump -U <db user> <db name> > backup.sql

# Keycloak data backup
sudo tar -czf keycloak-backup.tar.gz container-volume/keycloak/
```

### Update

```bash
# Update images
sudo docker compose -f docker-compose.yaml pull
sudo docker compose -f docker-compose.yaml up -d
```

## API Documentation

### Generate Swagger Documentation

```bash
cd ./src
swag init --output ./docs
```

### Access API Documentation

- **Online Documentation**: https://m-cmp.github.io/mc-iam-manager/
- **Local Documentation**: `http://localhost:<port>/swagger/index.html` (no login required; set `MC_IAM_MANAGER_SWAGGER_ENABLED=false` to disable)

## User Management

### Basic User Addition

1. **Platform Administrator Login**
   ```bash
   POST /api/auth/login
   {
     "id": "<MC_IAM_MANAGER_PLATFORMADMIN_ID>",
     "password": "<MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD>"
   }
   ```

2. **Add Users**
   - Create user accounts
   - Map users to roles
   - Share workspaces (optional)

### Role Management

**Default Roles:**
- `admin`: Administrator permissions
- `operator`: Operator permissions
- `viewer`: View permissions
- `billadmin`: Cost management permissions
- `billviewer`: Cost viewing permissions

## CSP Policy Management

CSP policies (AWS IAM policies) are registered in IAM Manager and attached to CSP Roles. IAM Manager applies each change to AWS through the management role, then records it in the DB. All routes are under `/api/csp-policies`. Read routes need a platform role; create, update, delete, sync, attach and detach need platform admin.

### Policy Types

| `policy_type` | Meaning | Create with | Allowed actions |
|---|---|---|---|
| `inline` | A private copy for **one** CSP Role | `name`, `policy_doc` | Create, edit document, attach to / detach from one Role |
| `managed` | AWS managed policy (`arn:aws:iam::aws:policy/...`) | `name`, `policy_arn` | Register, attach, detach. **The document cannot be edited** |
| `custom` | Customer managed policy, shared by many Roles | (A) `name` + `policy_doc`: IAM Manager creates `mciam-<name>` in AWS (the prefix is added only when `name` does not start with `mciam-`)<br>(B) `name` + `policy_arn`: registers an existing policy | Create, edit document, delete: `mciam-*` only. Attach / detach: any |

- An inline policy can be attached to only one CSP Role. Attaching it to a second Role returns `400` ("An inline policy can be attached to only one CSP Role…"). Use a `custom` policy to share permissions between Roles.
- `managed` accepts AWS managed ARNs only. Registering an ARN that does not exist succeeds, but the later attach fails in AWS (see [AWS Failures Return 200](#aws-failures-return-200)).

### Scope and Guard Rules

- IAM Manager writes only to IAM-managed resources.
  - Attach / detach work only on CSP Roles named `mciam-*`. Other Roles: `403 forbidden_policy`. Policies outside `mciam-*` can still be registered, attached and detached.
  - Creating, editing and deleting `custom` policies in AWS works only on `mciam-*` policies. Customer managed policies outside IAM are never changed; deleting one removes only the IAM record.
  - The management role cannot be a target: `409 protected`.
- Denied policies (`403 forbidden_policy`)
  - AWS managed `AdministratorAccess`, `IAMFullAccess`, `PowerUserAccess`: can be registered, attach returns `403` (detach is allowed)
  - Documents with an `Allow` statement whose `Action` is `*` or `iam:*`, or that use `NotAction`: rejected on create and update (`inline`, `custom`) and on `inline` attach
- Changes to a policy in use (`409 conflict`)
  - A policy is in use while it is attached in AWS (`aws_status` `applied`, `detach_failed` or empty). Attachments that failed to apply (`failed`) do not block changes; fix the ARN or name, then send the attach request again.
  - Changing an `inline` name or a policy ARN while the policy is in use. Detach first. (`managed` and `custom` names: see Renaming below.)
  - Deleting a policy while it is attached to a Role (any `aws_status`, including `failed`), or in AWS outside IAM. A `custom` policy is deleted only when it has no IAM mapping and its AWS `AttachmentCount` is 0.
  - Creating a policy with a name that already exists
  - Editing the document of an inline policy that is already attached to more than one Role (old data)
- Renaming: names that exist in AWS cannot be changed. `managed` (AWS managed policy ARN) and `custom` with an ARN → `400`; older `custom` rows without an ARN change only in the DB; `inline` → `409 conflict` while in use, allowed otherwise. Omitting `name` or sending the current name is not a rename.
- Sync (`POST /api/csp-policies/sync`) imports policies of one CSP account. `policy_scope: "Local"` (default) imports only `mciam-*` customer managed policies as `custom`; `AWS` imports AWS managed policies as `managed`; `All` does both. Policies are matched by account + ARN.
  - AWS is called with a management IdP Config chosen as in [AWS SAML-only Accounts](#aws-saml-only-accounts): the only active OIDC IdP Config with `role_arn`, or, when there is no such OIDC config, the only active SAML IdP Config with all management values. Otherwise sync returns `400 invalid_request` (the message says what to fix). SECRET_KEY configs are not used.

### API Reference

Request and response fields are snake_case, except the attach / detach response (camelCase).

| Function | Call | Request | Success response |
|---|---|---|---|
| List | `POST /api/csp-policies/list` | `{csp_account_id?, policy_type?, name?}` | `CspPolicy[]` |
| Get | `GET /api/csp-policies/id/{policyId}` | - | `CspPolicy` |
| Create | `POST /api/csp-policies` | `{name, csp_account_id, policy_type, policy_arn?, policy_doc?, description?}` | `201 CspPolicy` |
| Update | `PUT /api/csp-policies/id/{policyId}` | `{name?, policy_arn?, policy_doc?, description?}` (changed fields only) | `200` `CspPolicy` fields + `bindingResults[]` + `warnings[]` |
| Delete | `DELETE /api/csp-policies/id/{policyId}` | - | `204` |
| Document | `GET /api/csp-policies/id/{policyId}/document` | - | Document stored in the DB. For `managed` / `custom` without a stored document, read from AWS and returned as policy JSON in the same format (no `document` wrapper, not saved). Reading from AWS uses the IdP Config of the CSP Roles the policy is attached to, or the account rule of sync when that does not decide it (`400` when it cannot be decided) |
| Role policies | `GET /api/csp-policies/role/{roleId}` | - | `CspPolicy` fields + `aws_status` (`applied` / `failed` / `detach_failed` / empty) + `last_error` + `applied_at` |
| Attach | `POST /api/csp-policies/attach` | `{csp_role_id, csp_policy_id}` (numbers) | `200 {result: applied\|failed, cspRoleId, cspPolicyId, awsStatus, errorCode?, message, warnings[]}` |
| Detach | `POST /api/csp-policies/detach` | `{csp_role_id, csp_policy_id}` | `200 {result: detached\|detach_failed, ...}` |
| Sync | `POST /api/csp-policies/sync` | `{csp_account_id, policy_scope: Local\|AWS\|All}` | `CspPolicy[]` |

`csp_account_id` values come from `POST /api/csp-accounts/list`. An empty `aws_status` means a mapping created before AWS apply was added; request attach again to apply it.

### Error Codes

All errors have the form `{error, errorCode}`.

| HTTP | `errorCode` | When |
|---|---|---|
| 400 | `invalid_request` | Missing or invalid fields, second Role for an inline policy, document edit on `managed`, `managed` / `custom` rename |
| 403 | `forbidden_policy` | Role outside `mciam-*` (attach / detach), document edit of a `custom` policy outside `mciam-*`, denied policy, document with `Action: *` / `iam:*` / `NotAction` |
| 404 | `not_found` | Role or policy not found, or the policy is not attached to the Role (detach), or the policy does not exist in AWS (document) |
| 409 | `conflict` | `inline` name or policy ARN change while in use, delete while attached to a Role, delete while the policy is attached to AWS entities outside IAM, duplicate name, multi-Role inline document edit |
| 409 | `protected` | The target is the management role |
| 500 | `db_error` | DB update failed (the AWS change is reverted) |
| 502 | `csp_error` | AWS call failed while creating, updating or deleting a `custom` policy, reading a document from AWS, or listing policies for sync (the DB is not changed) |

### AWS Failures Return 200

When AWS rejects an attach, detach or inline document update, the API still returns **200**. Check the body, not the HTTP status:

- Attach / detach: `result` is `failed` or `detach_failed`, `errorCode` is `csp_error`, and `warnings` holds the AWS error. The mapping is kept with `aws_status` `failed` / `detach_failed` and `last_error`.
- Update: check `warnings` and `bindingResults`.
- Role policies: rows with `aws_status` other than `applied` are not in effect in AWS.

To retry, fix the cause (for example the ARN, the document or the management role permissions) and send the same attach or detach request again. IAM Manager re-applies the mapping and updates `aws_status`. If the policy itself is wrong, detach it, update it, and attach it again.

Example: attach a managed policy whose ARN does not exist in AWS.

```bash
curl -s -X POST "https://<iam-manager-host>/api/csp-policies/attach" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"csp_role_id": 12, "csp_policy_id": 34}'
# 200 {"result":"failed","cspRoleId":12,"cspPolicyId":34,"awsStatus":"failed",
#      "errorCode":"csp_error","message":"...","warnings":["... NoSuchEntity ..."]}
```

Example: create a `custom` policy from a document (IAM Manager creates `mciam-<name>` in AWS).

```bash
curl -s -X POST "https://<iam-manager-host>/api/csp-policies" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
        "name": "s3-read",
        "csp_account_id": 1,
        "policy_type": "custom",
        "policy_doc": {
          "Version": "2012-10-17",
          "Statement": [{"Effect": "Allow", "Action": ["s3:ListBucket", "s3:GetObject"], "Resource": "*"}]
        }
      }'
# 201 CspPolicy
```

### Management Role Permissions

IAM Manager calls AWS with the management role (`mciam-admin`). Besides the role permissions used for CSP Role setup, it needs:

- Attach / detach on `arn:aws:iam::<account-id>:role/mciam-*`: `iam:AttachRolePolicy`, `iam:DetachRolePolicy`, `iam:PutRolePolicy`, `iam:DeleteRolePolicy`
- Policy definitions on `arn:aws:iam::<account-id>:policy/mciam-*`: create, version create / list / delete, get and delete (`iam:CreatePolicy`, `iam:CreatePolicyVersion`, `iam:ListPolicyVersions`, `iam:DeletePolicyVersion`, `iam:GetPolicy`, `iam:GetPolicyVersion`, `iam:DeletePolicy`)
- `iam:ListPolicies` on `*` (sync)
- AWS managed policy documents on `arn:aws:iam::aws:policy/*`: `iam:GetPolicy`, `iam:GetPolicyVersion`

Without these permissions, the calls fail as described above (`200` with `failed`, or `502 csp_error`). Reading a document from AWS also returns `502 csp_error`.

### Existing Data

Rows created before the policy types above were defined are not migrated automatically. Use the migration SQL in the release notes.

## Temporary Credentials and Region

`POST /api/workspaces/temporary-credentials` (issue) and `POST /api/workspaces/credentials/validate` (diagnose) take an optional `region`. IAM Manager decides the region in this order:

1. `region` in the request (`regionSource: "request"`)
2. `account_info.region` of the CSP account that owns the target CSP Role (`regionSource: "account"`)
3. The CSP default region, Seoul (`regionSource: "default"`). `warnings` says that the account region is not set.

| CSP | Default region |
|---|---|
| aws | `ap-northeast-2` |
| tencent | `ap-seoul` |
| alibaba | `ap-northeast-2` (written to the response only; Alibaba STS uses one endpoint) |
| gcp, others | none: proceeds without a region (`regionSource: "none"`) |

- The response includes `region` (the value actually used), `regionSource` and `warnings`.
- An invalid `region` format returns `400 invalid_region` (valid examples: `ap-northeast-2`, `ap-seoul`, `cn-hangzhou`, `asia-northeast3`).
- At runtime IAM Manager does **not** read the `AWS_REGION` environment variable. Readiness checks, IdP Config connection tests and CSP account checks use the same order.

### Endpoints

- AWS: the SDK calls the regional STS endpoint of the chosen region, `https://sts.{region}.amazonaws.com`.
- Tencent: `https://sts.tencentcloudapi.com` with the region in the `X-TC-Region` header. Alibaba: `https://sts.aliyuncs.com`.
- Endpoint settings are kept but **none of them changes the address that is called**: `TEMPORARY_SECURITY_CREDENTIALS_ENDPOINT_AWS` (`.env`), `MC_IAM_MANAGER_AWS_STS_ENDPOINT` (mc-admin-cli `.env`), `sts_endpoint` in the IdP Config, and `AWS_STS_ENDPOINT` (read only by the `src/csp/aws` package, which the server does not use).

### CSP Account Region

- Set the default region in `account_info.region` of the CSP account (`POST /api/csp-accounts`, `PUT /api/csp-accounts/id/{id}`, or the Cloud SP screen). It is optional for every CSP; when set its format is checked.
  - Update: if `account_info` has no `region` key, the existing region is kept. `"region": ""` removes it. Other keys of `account_info` are replaced as before.
- The initial value of the AWS default CSP account (`aws-default`) comes from `MC_IAM_MANAGER_AWS_DEFAULT_REGION` in mc-admin-cli `.env` (default `ap-northeast-2`). It is used only when the account is created at initial setup.

```sql
-- CSP accounts without a region (they use the default region)
SELECT id, name, csp_type, account_info FROM mcmp_csp_accounts
 WHERE coalesce(account_info->>'region', '') = '';
```

## AWS SAML-only Accounts

An AWS account can be managed and used with SAML IdP Configs only (no OIDC IdP Config). IAM Manager then uses two Keycloak service accounts instead of the platform administrator's password:

| Purpose | Exchange client (service account) | SAML client | IdP Config key |
|---|---|---|---|
| Management (create roles, attach policies, trust policies, policy sync) | `mciam-saml-mgmt` | `https://signin.aws.amazon.com/saml` | `management_saml_client_id` |
| User temporary credentials | `mciam-saml-issue` | `urn:amazon:webservices` | `saml_client_id` |

The two client keys never replace each other, and the same client cannot be used for both. Each call gets a token, exchanges it for a SAML assertion and logs out; assertions are not cached, logged or stored.

### Which IdP Config Is Used

- Management uses a SAML IdP Config only when it is active and has `role_arn`, `saml_provider_arn` and `management_saml_client_id`. If any of them is missing, the account's single active OIDC IdP Config is used instead. If the SAML call fails, IAM Manager does not fall back to OIDC.
- Work on one CSP Role uses the IdP Config of that Role. Reading or updating a policy document uses the IdP Config of the Roles the policy is attached to. When that does not decide it, the account rule applies: one OIDC config, otherwise one complete SAML config, otherwise `400`.
- Updating a document is `400` when one of the related Roles has an inactive IdP Config or an IdP Config of another account.
- A mapped CSP Role cannot be moved to an IdP Config of another auth method (`400`). Unmap it first.

### Setup Order

1. In AWS, register the Keycloak realm SAML metadata as a SAML identity provider, and create the management role. The management role trusts only that provider (`SAML:aud` = `https://signin.aws.amazon.com/saml`) and has only the permissions IAM Manager needs on the roles and policies it manages.
2. Create the SAML IdP Config with `role_arn` (management role), `saml_provider_arn` and `management_saml_client_id`.
3. Run `POST /api/setup/keycloak-saml` with `{"cspIdpConfigId": <id>}` (platform administrator). It creates only what is missing: both exchange clients, both SAML clients, their token-exchange policies and the management role pair. Existing settings are never changed; differences are returned as `needs_attention`. Run it again after fixing anything.
4. Check `GET /api/csp-accounts/id/{accountId}/readiness`. The connection test (stage 4) also tests SAML IdP Configs with all management values.
5. To issue user credentials with the service account, set `saml_client_id` in the IdP Config (see the next section for existing installations), then create or map the target CSP Roles.

When Keycloak admin event details ("Include representation") are on, client secrets can be stored in the admin events. The setup API reports this (`adminEventDetails`) but does not change it.

### User Credentials

- When the IdP Config of a CSP Role has `saml_client_id`, AWS temporary credentials are issued with `mciam-saml-issue`. Without it, the platform administrator password grant is used as before.
- The SAML client is `extendedConfig.saml_client_id` of the CSP Role, otherwise `saml_client_id` of its IdP Config. Environment variables are not used.
- Each target role needs a role pair (`RoleARN,ProviderARN`) as a client role of the user SAML client, assigned to the `mciam-saml-issue` service account. IAM Manager adds it when the role is mapped, updates it when the role ARN or SAML client changes, and removes it when the CSP Role is deleted. Unmapping does not remove it.
- If the pair is missing or failed, issuing returns `400` with the next step. If the exchange fails, the password grant is not used instead.
- Responses of mapping (`POST /api/roles/csp-roles`, Master Role `cspRoles`), CSP Role update and IdP Config save include `samlPair` / `samlPairs` and `warnings` when a pair was handled. Keycloak failures do not undo the save.
- `POST /api/setup/keycloak-saml/role-pairs/sync` computes the pairs that must exist from the mappings and CSP Roles and fixes Keycloak. `dryRun` is `true` by default and returns what would be created, repaired or removed and why. Only pairs that IAM Manager created or assigned are removed; pairs created by an administrator, hard-coded mappers and management pairs are kept.
- The role session name changes from the platform administrator's user name to `service-account-mciam-saml-issue`, and the SAML NameID becomes the service account's value. Update CloudTrail searches, alerts and trust policy conditions such as `SAML:sub` that depend on them.

### User Exchange Policy

The token-exchange permission of the user SAML client should have one client policy (logic POSITIVE) that only this permission uses and that allows `mciam-saml-issue` (and the existing OIDC client if the password grant must keep working). The setup API checks this and, when it differs, returns `guidance` without changing the policy:

- **Case A** — the policy is used only by this permission: send the policy's full current value with `mciam-saml-issue` added to `clients`. Sending only some fields removes values such as the description.
- **Case B** — another permission uses the same policy: adding the client there would allow the exchange to that client too. Create a new client policy for this permission, then replace the permission's policy list with only the new policy **in one PUT** of the full permission value. If the new policy is attached next to the old one, the new client is refused until the old one is removed (UNANIMOUS).
- Run the setup API again and check that the item is unchanged.

### Switching an Existing Installation

1. Run the setup API and fix the user exchange policy (case A or B) until it is unchanged.
2. Set `saml_client_id` in the SAML IdP Config. Saving it creates the role pairs of the CSP Roles mapped to that config and returns them in `samlPairs`. If an item failed, fix the cause and run `POST /api/setup/keycloak-saml/role-pairs/sync` with `{"dryRun": false}`.
3. Issue a credential and check the session name in CloudTrail.

Between saving the value and creating the pairs (within the same request), or after a Keycloak failure until the sync, issuing with those roles can return `400`. Removing `saml_client_id` returns to the password grant and keeps the pairs.

### Remaining Management Pairs

If the setup API reports that a management pair was not registered or that an earlier pair remains, the pair may still exist in Keycloak. Check the client roles of the management SAML client and the roles of the `mciam-saml-mgmt` service account, and remove them yourself if they are not needed.

### Limits

- Role pair changes are ordered only within one IAM Manager process. With several instances changing the same CSP Role at the same time, run the sync afterwards.
- One service account can hold up to 100 role pairs, and a pair can be up to 255 characters.
- Other CSPs (GCP, Alibaba, Tencent) still use the password grant for SAML.
- Right after a target role is created in AWS, issuing with it can fail with `403` for a few seconds until the AWS IAM change propagates. Retry after a short wait.

## Troubleshooting

### `mc-iam-manager` Stays Unhealthy After Install

If `docker compose ps` shows `mc-iam-manager` as **unhealthy** and
`docker logs mc-iam-manager-post-initial` ends with
`ERROR: 1_setup_auto.sh failed`, the post-init container ran before
mc-iam-manager finished its first boot (cold-start timing race).

Recovery:

```bash
# 1. Confirm all prerequisites are healthy
docker compose ps

# 2. Remove the exited post-init container, then re-run it
docker rm mc-iam-manager-post-initial 2>/dev/null
docker compose up -d mc-iam-manager-post-initial
docker logs -f mc-iam-manager-post-initial
# Each of the 8 setup steps should finish with ✓
# (Step 1 is skipped if the platform admin already exists)

# 3. Verify
curl -s http://localhost:${MC_IAM_MANAGER_PORT}/readyz | jq .
# Expected: "status": "healthy"
```

- If Step 2 fails with HTTP 401, check `MC_IAM_MANAGER_PLATFORMADMIN_ID` / `_PASSWORD`. Changing `.env` does not change an existing user's password.
- If the first run stopped partway through Step 1, the predefined Keycloak realm roles and the default company may be missing. A re-run does not create them.
- On a system already in use, a re-run resets the Keycloak redirect URIs (Step 7) and moves all projects to the first workspace (Step 8).

> The post-init container is idempotent — it is safe to re-run.

### Directory Permission Error When Running `0_preset_dev.sh`

If `0_preset_dev.sh` fails with `Cannot create ... / is not writable`, root-owned files
from a previous Docker run are blocking access. Clean them up and retry:

```bash
sudo rm -rf container-volume/mc-iam-manager/postgres container-volume/mc-iam-manager/keycloak
./conf/mc-iam-manager/0_preset_dev.sh
```

---

## Contributing

- **Report Issues**: [GitHub Issues](https://github.com/m-cmp/mc-iam-manager/issues)
- **Discussions**: [GitHub Discussions](https://github.com/m-cmp/mc-iam-manager/discussions)
- **Suggest Ideas**: [GitHub Issues](https://github.com/m-cmp/mc-iam-manager/issues)

## License

[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager?ref=badge_large)

This project is distributed under the Apache 2.0 License.
