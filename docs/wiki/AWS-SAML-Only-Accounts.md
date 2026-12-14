# AWS SAML-only Accounts

See [CSP Integration](CSP-Integration) for the general credential flow.

An AWS account can be managed and used with SAML IdP Configs only (no OIDC IdP Config). IAM Manager then uses two Keycloak service accounts instead of the platform administrator's password:

| Purpose | Exchange client (service account) | SAML client | IdP Config key |
|---|---|---|---|
| Management (create roles, attach policies, trust policies, policy sync) | `mciam-saml-mgmt` | `https://signin.aws.amazon.com/saml` | `management_saml_client_id` |
| User temporary credentials | `mciam-saml-issue` | `urn:amazon:webservices` | `saml_client_id` |

The two client keys never replace each other, and the same client cannot be used for both. Each call gets a token, exchanges it for a SAML assertion and logs out; assertions are not cached, logged or stored.

## Which IdP Config Is Used

- Management uses a SAML IdP Config only when it is active and has `role_arn`, `saml_provider_arn` and `management_saml_client_id`. If any of them is missing, the account's single active OIDC IdP Config is used instead. If the SAML call fails, IAM Manager does not fall back to OIDC.
- Work on one CSP Role uses the IdP Config of that Role. Reading or updating a policy document uses the IdP Config of the Roles the policy is attached to. When that does not decide it, the account rule applies: one OIDC config, otherwise one complete SAML config, otherwise `400`.
- Updating a document is `400` when one of the related Roles has an inactive IdP Config or an IdP Config of another account.
- A mapped CSP Role cannot be moved to an IdP Config of another auth method (`400`). Unmap it first.

## Setup Order

1. In AWS, register the Keycloak realm SAML metadata as a SAML identity provider, and create the management role. The management role trusts only that provider (`SAML:aud` = `https://signin.aws.amazon.com/saml`) and has only the permissions IAM Manager needs on the roles and policies it manages.
2. Create the SAML IdP Config with `role_arn` (management role), `saml_provider_arn` and `management_saml_client_id`.
3. Run `POST /api/setup/keycloak-saml` with `{"cspIdpConfigId": <id>}` (platform administrator). It creates only what is missing: both exchange clients, both SAML clients, their token-exchange policies and the management role pair. Existing settings are never changed; differences are returned as `needs_attention`. Run it again after fixing anything.
4. Check `GET /api/csp-accounts/id/{accountId}/readiness`. The connection test (stage 4) also tests SAML IdP Configs with all management values.
5. To issue user credentials with the service account, set `saml_client_id` in the IdP Config (see the next section for existing installations), then create or map the target CSP Roles.

When Keycloak admin event details ("Include representation") are on, client secrets can be stored in the admin events. The setup API reports this (`adminEventDetails`) but does not change it.

## User Credentials

- When the IdP Config of a CSP Role has `saml_client_id`, AWS temporary credentials are issued with `mciam-saml-issue`. Without it, the platform administrator password grant is used as before.
- The SAML client is `extendedConfig.saml_client_id` of the CSP Role, otherwise `saml_client_id` of its IdP Config. Environment variables are not used.
- Each target role needs a role pair (`RoleARN,ProviderARN`) as a client role of the user SAML client, assigned to the `mciam-saml-issue` service account. IAM Manager adds it when the role is mapped, updates it when the role ARN or SAML client changes, and removes it when the CSP Role is deleted. Unmapping does not remove it.
- If the pair is missing or failed, issuing returns `400` with the next step. If the exchange fails, the password grant is not used instead.
- Responses of mapping (`POST /api/roles/csp-roles`, Master Role `cspRoles`), CSP Role update and IdP Config save include `samlPair` / `samlPairs` and `warnings` when a pair was handled. Keycloak failures do not undo the save.
- `POST /api/setup/keycloak-saml/role-pairs/sync` computes the pairs that must exist from the mappings and CSP Roles and fixes Keycloak. `dryRun` is `true` by default and returns what would be created, repaired or removed and why. Only pairs that IAM Manager created or assigned are removed; pairs created by an administrator, hard-coded mappers and management pairs are kept.
- The role session name changes from the platform administrator's user name to `service-account-mciam-saml-issue`, and the SAML NameID becomes the service account's value. Update CloudTrail searches, alerts and trust policy conditions such as `SAML:sub` that depend on them.

## User Exchange Policy

The token-exchange permission of the user SAML client should have one client policy (logic POSITIVE) that only this permission uses and that allows `mciam-saml-issue` (and the existing OIDC client if the password grant must keep working). The setup API checks this and, when it differs, returns `guidance` without changing the policy:

- **Case A** — the policy is used only by this permission: send the policy's full current value with `mciam-saml-issue` added to `clients`. Sending only some fields removes values such as the description.
- **Case B** — another permission uses the same policy: adding the client there would allow the exchange to that client too. Create a new client policy for this permission, then replace the permission's policy list with only the new policy **in one PUT** of the full permission value. If the new policy is attached next to the old one, the new client is refused until the old one is removed (UNANIMOUS).
- Run the setup API again and check that the item is unchanged.

## Switching an Existing Installation

1. Run the setup API and fix the user exchange policy (case A or B) until it is unchanged.
2. Set `saml_client_id` in the SAML IdP Config. Saving it creates the role pairs of the CSP Roles mapped to that config and returns them in `samlPairs`. If an item failed, fix the cause and run `POST /api/setup/keycloak-saml/role-pairs/sync` with `{"dryRun": false}`.
3. Issue a credential and check the session name in CloudTrail.

Between saving the value and creating the pairs (within the same request), or after a Keycloak failure until the sync, issuing with those roles can return `400`. Removing `saml_client_id` returns to the password grant and keeps the pairs.

## Remaining Management Pairs

If the setup API reports that a management pair was not registered or that an earlier pair remains, the pair may still exist in Keycloak. Check the client roles of the management SAML client and the roles of the `mciam-saml-mgmt` service account, and remove them yourself if they are not needed.

## Limits

- Role pair changes are ordered only within one IAM Manager process. With several instances changing the same CSP Role at the same time, run the sync afterwards.
- One service account can hold up to 100 role pairs, and a pair can be up to 255 characters.
- Other CSPs (GCP, Alibaba, Tencent) still use the password grant for SAML.
- Right after a target role is created in AWS, issuing with it can fail with `403` for a few seconds until the AWS IAM change propagates. Retry after a short wait.
