# CSP Policy Management

See [CSP Integration](CSP-Integration) for accounts, IdP configs and CSP roles.

CSP policies (AWS IAM policies) are registered in IAM Manager and attached to CSP Roles. IAM Manager applies each change to AWS through the management role, then records it in the DB. All routes are under `/api/csp-policies`. Read routes need a platform role; create, update, delete, sync, attach and detach need platform admin.

## Policy Types

| `policy_type` | Meaning | Create with | Allowed actions |
|---|---|---|---|
| `inline` | A private copy for **one** CSP Role | `name`, `policy_doc` | Create, edit document, attach to / detach from one Role |
| `managed` | AWS managed policy (`arn:aws:iam::aws:policy/...`) | `name`, `policy_arn` | Register, attach, detach. **The document cannot be edited** |
| `custom` | Customer managed policy, shared by many Roles | (A) `name` + `policy_doc`: IAM Manager creates `mciam-<name>` in AWS (the prefix is added only when `name` does not start with `mciam-`)<br>(B) `name` + `policy_arn`: registers an existing policy | Create, edit document, delete: `mciam-*` only. Attach / detach: any |

- An inline policy can be attached to only one CSP Role. Attaching it to a second Role returns `400` ("An inline policy can be attached to only one CSP Role…"). Use a `custom` policy to share permissions between Roles.
- `managed` accepts AWS managed ARNs only. Registering an ARN that does not exist succeeds, but the later attach fails in AWS (see [AWS Failures Return 200](#aws-failures-return-200)).

## Scope and Guard Rules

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
  - AWS is called with a management IdP Config chosen as in [AWS SAML-only Accounts](AWS-SAML-Only-Accounts): the only active OIDC IdP Config with `role_arn`, or, when there is no such OIDC config, the only active SAML IdP Config with all management values. Otherwise sync returns `400 invalid_request` (the message says what to fix). SECRET_KEY configs are not used.

## API Reference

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

## Error Codes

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

## AWS Failures Return 200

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

## Management Role Permissions

IAM Manager calls AWS with the management role (`mciam-admin`). Besides the role permissions used for CSP Role setup, it needs:

- Attach / detach on `arn:aws:iam::<account-id>:role/mciam-*`: `iam:AttachRolePolicy`, `iam:DetachRolePolicy`, `iam:PutRolePolicy`, `iam:DeleteRolePolicy`
- Policy definitions on `arn:aws:iam::<account-id>:policy/mciam-*`: create, version create / list / delete, get and delete (`iam:CreatePolicy`, `iam:CreatePolicyVersion`, `iam:ListPolicyVersions`, `iam:DeletePolicyVersion`, `iam:GetPolicy`, `iam:GetPolicyVersion`, `iam:DeletePolicy`)
- `iam:ListPolicies` on `*` (sync)
- AWS managed policy documents on `arn:aws:iam::aws:policy/*`: `iam:GetPolicy`, `iam:GetPolicyVersion`

Without these permissions, the calls fail as described above (`200` with `failed`, or `502 csp_error`). Reading a document from AWS also returns `502 csp_error`.

## Existing Data

Rows created before the policy types above were defined are not migrated automatically. Use the migration SQL in the release notes.
