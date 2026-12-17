# Azure OIDC 설정 절차

Keycloak 을 Microsoft Entra ID 앱의 Federated identity credential 로 신뢰하게 하고, mc-iam-manager 가 ARM access token 을 발급하게 하는 절차입니다. Azure 에는 범용 SAML federation 이 없어 OIDC 만 지원합니다.

공통 단계(화면·API 호출 방법, 역할 매핑, 사용자 할당)는 [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)를 따릅니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. client_credentials<br/>(OIDC 클라이언트, access 토큰)"| KC["Keycloak realm"]
    IAM -->|"2. client_credentials + client_assertion<br/>(scope management.azure.com/.default)"| AAD["login.microsoftonline.com"]
    AAD -.->|"iss · sub · aud 확인"| FIC["App 의 Federated credential"]
```

- mc-iam-manager 는 OIDC 클라이언트 서비스 계정의 **access 토큰**을 `client_assertion` 으로 보냅니다.
- Federated credential 은 토큰의 `iss`·`sub`·`aud` 가 등록 값과 **정확히** 같아야 받습니다.
  - `sub` 는 Keycloak 서비스 계정의 UUID 입니다.
  - `aud` 는 access 토큰 `aud` 값 중 하나(예: `account`)입니다.
- 응답은 ARM access token(`accessToken`, `tokenType: Bearer`)입니다. 리전 없이 진행합니다.
- 권한은 App(서비스 주체)에 준 RBAC 역할입니다.

### 표기

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<OIDC_CLIENT>` | `MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME` |
| `<TENANT_ID>` / `<SUBSCRIPTION_ID>` | Entra 테넌트 / 구독 |
| `<APP_ID>` | App registration 의 Application (client) ID |
| `<KC_SA_SUB>` | `<OIDC_CLIENT>` 서비스 계정의 `sub` |
| `<FIC_NAME>` | Federated credential 이름 |

## 1. Keycloak (확인만)

access 토큰의 `iss`·`sub`·`aud` 를 확인합니다.

```bash
curl -s -X POST "<ISSUER>/protocol/openid-connect/token" \
  -d grant_type=client_credentials -d client_id=<OIDC_CLIENT> -d client_secret=<OIDC_CLIENT_SECRET> \
  | jq -r .access_token | cut -d. -f2 | base64 -d 2>/dev/null | jq '{iss, sub, aud}'
```

> **`sub` 는 Keycloak 에서 OIDC 클라이언트를 다시 만들면 바뀝니다**(재설치 포함). 바뀌면 2절의 Federated credential subject 를 새 값으로 바꿔야 합니다.

## 2. Azure 설정

1. **App registration** 을 만듭니다(Single tenant, 리디렉션 URI 없음). `<APP_ID>`·`<TENANT_ID>` 를 확인합니다.
2. **Federated credential** 추가: App → Certificates & secrets → Federated credentials → Other issuer

   | 필드 | 값 |
   |---|---|
   | Issuer | `<ISSUER>` (토큰 `iss` 와 정확히 같게) |
   | Subject identifier | `<KC_SA_SUB>` |
   | Audience | access 토큰 `aud` 중 하나 (예: `account`) |
   | Name | `<FIC_NAME>` |

3. **RBAC**: 구독(또는 리소스 그룹) → Access control (IAM) → App 에 필요한 역할만 할당(예: `Reader`). 새 App 이 검색에 안 보이면 서비스 주체 Object ID 로 찾습니다.

subject 를 CLI 로 바꿀 때는 `--parameters` 에 전체 값을 넣어야 합니다(`--subject` 만으로는 안 됨). 반영까지 수십 초 걸릴 수 있습니다.

```bash
az ad app federated-credential show --id <APP_ID> --federated-credential-id <FIC_NAME> > fic-backup.json
jq --arg s "<KC_SA_SUB>" '{issuer, audiences, subject: $s}' fic-backup.json > fic.json
az ad app federated-credential update --id <APP_ID> --federated-credential-id <FIC_NAME> --parameters fic.json
```

## 3. mc-iam-manager 등록

```js
await api('POST', '/api/csp-accounts', { name: 'azure-main', csp_type: 'azure', account_info: { tenant_id: '<TENANT_ID>', subscription_id: '<SUBSCRIPTION_ID>' } });
await api('POST', '/api/csp-idp-configs', { name: 'azure-oidc', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'OIDC',
  config: { tenant_id: '<TENANT_ID>', client_id: '<APP_ID>' } });
await api('POST', '/api/roles/csp', {
  cspRoleName: 'azure-reader', cspType: 'azure', authMethod: 'OIDC', cspIdpConfigId: <IDP_CONFIG_ID>,
  idpIdentifier: '<FIC_NAME>', iamIdentifier: '<APP_ID>'
});
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'azure', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'OIDC' });
```

| 값 | 용도 |
|---|---|
| IdP Config `tenant_id`, `client_id` | 발급에 실제로 쓰는 값. 둘 중 하나라도 없으면 발급 오류 |
| CSP Role IDP·IAM Identifier | 발급에는 쓰지 않지만 OIDC 매핑에 필요해 비우지 않습니다. 식별하기 쉬운 값(Federated credential 이름, App ID) 권장 |

## 4. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials', { workspaceId: '<WORKSPACE_ID>', cspType: 'azure', authMethod: 'OIDC' });
```

```bash
echo "$TOKEN" | cut -d. -f2 | base64 -d 2>/dev/null | jq '{aud, appid, tid}'   # aud = https://management.azure.com
curl -s -H "Authorization: Bearer $TOKEN" \
  "https://management.azure.com/subscriptions/<SUBSCRIPTION_ID>/resourcegroups?api-version=2021-04-01" | jq '.value | length'
```

## 5. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| `AADSTS70021: No matching federated identity record found` | Federated credential 의 issuer·subject·audience 중 하나가 토큰과 다름. Keycloak 재설치 뒤 `sub` 변경이 흔함 | 1절로 현재 값 확인 후 2절 |
| `Azure OIDC requires tenant_id and client_id in CspIdpConfig` | IdP Config 값 누락 | 3절 |
| `AADSTS700016: Application ... was not found` | `client_id`·`tenant_id` 오타 | App registration 값 확인 |
| ARM 조회 `AuthorizationFailed` | App 에 RBAC 역할이 없음 | 2-3 |

## 관련 문서

- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)
- [CSP Integration](CSP-Integration)
