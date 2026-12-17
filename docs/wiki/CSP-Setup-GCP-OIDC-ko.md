# GCP OIDC 설정 절차

Keycloak 을 GCP Workload Identity Federation(WIF)의 OIDC provider 로 등록하고, mc-iam-manager 가 STS 토큰 교환과 서비스 계정 가장(impersonation)으로 GCP access token 을 발급하게 하는 절차입니다.

공통 단계(화면·API 호출 방법, 역할 매핑, 사용자 할당)는 [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)를 따릅니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. client_credentials<br/>(OIDC 클라이언트, ID 토큰)"| KC["Keycloak realm"]
    IAM -->|"2. STS token exchange<br/>(audience = WIF provider)"| STS["sts.googleapis.com"]
    IAM -->|"3. generateAccessToken<br/>(서비스 계정)"| IAMC["iamcredentials.googleapis.com"]
    STS -.->|"issuer JWKS 로 서명 확인"| P["WIF OIDC provider"]
```

- mc-iam-manager 는 OIDC 클라이언트의 서비스 계정으로 **ID 토큰**(`aud` = `<OIDC_CLIENT>`)을 받습니다. access 토큰의 `aud` 는 배열이라 쓰지 않습니다.
- WIF 의 principal 은 `google.subject = assertion.sub` 입니다. 즉 **Keycloak 서비스 계정의 `sub`(UUID)** 가 GCP principal 이 됩니다.
- 응답은 OAuth2 access token(`accessToken`, `tokenType: Bearer`)입니다. 리전 없이 진행합니다(`regionSource: none`).
- mc-iam-manager 는 GCP 에 리소스를 만들지 않습니다.

### 표기

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<OIDC_CLIENT>` | `MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME` |
| `<PROJECT_ID>` / `<PROJECT_NUMBER>` | GCP 프로젝트 ID / 번호 |
| `<POOL>` / `<PROVIDER>` | WIF pool / OIDC provider ID |
| `<SA_EMAIL>` | 발급에 쓸 서비스 계정 |
| `<KC_SA_SUB>` | `<OIDC_CLIENT>` 서비스 계정의 `sub` (아래 1절) |

## 1. Keycloak (확인만)

`<OIDC_CLIENT>` 가 있고 Service accounts 가 켜져 있으면 됩니다. GCP principal 바인딩에 쓸 `sub` 를 확인합니다.

```bash
curl -s -X POST "<ISSUER>/protocol/openid-connect/token" \
  -d grant_type=client_credentials -d client_id=<OIDC_CLIENT> -d client_secret=<OIDC_CLIENT_SECRET> -d scope=openid \
  | jq -r .id_token | cut -d. -f2 | base64 -d 2>/dev/null | jq '{iss, aud, sub}'
```

> **`sub` 는 Keycloak 에서 OIDC 클라이언트를 다시 만들면 바뀝니다**(재설치 포함). 바뀌면 4절의 principal 바인딩을 새 값으로 다시 해야 합니다.

## 2. GCP WIF OIDC provider

```bash
gcloud iam workload-identity-pools create <POOL> --location=global --project=<PROJECT_ID>
gcloud iam workload-identity-pools providers create-oidc <PROVIDER> \
  --workload-identity-pool=<POOL> --location=global --project=<PROJECT_ID> \
  --issuer-uri="<ISSUER>" --allowed-audiences="<OIDC_CLIENT>" \
  --attribute-mapping="google.subject=assertion.sub" \
  --attribute-condition='assertion.aud == "<OIDC_CLIENT>" || "<OIDC_CLIENT>" in assertion.aud'
```

- JWKS 는 issuer 에서 읽습니다. Keycloak 서명 키가 바뀌어도 provider 를 고칠 필요가 없습니다.
- `attributeCondition` 을 `"<OIDC_CLIENT>" in assertion.aud` 만으로 두면, `aud` 가 문자열인 ID 토큰이 `The given credential is rejected by the attribute condition` 으로 거부됩니다. 위처럼 문자열 비교를 함께 둡니다.

## 3. 서비스 계정

- 발급받은 토큰의 권한은 이 서비스 계정의 권한입니다. 필요한 만큼만 줍니다(예: `roles/compute.viewer`).
- 넓은 권한(예: `compute.admin`, `iam.serviceAccountAdmin`)이 있는 서비스 계정은 쓰지 않습니다.

## 4. principal 바인딩

서비스 계정에 WIF principal 이 가장(impersonation)할 수 있게 두 역할을 줍니다.

```bash
PRINCIPAL="principal://iam.googleapis.com/projects/<PROJECT_NUMBER>/locations/global/workloadIdentityPools/<POOL>/subject/<KC_SA_SUB>"
for R in roles/iam.workloadIdentityUser roles/iam.serviceAccountTokenCreator; do
  gcloud iam service-accounts add-iam-policy-binding <SA_EMAIL> --member="$PRINCIPAL" --role=$R
done
```

## 5. mc-iam-manager 등록

> **수행 위치: 브라우저 개발자 도구** ([사용법](CSP-Temporary-Credential-Guide-ko#개발자-도구에서-api-호출하기))

```js
await api('POST', '/api/csp-accounts', { name: 'gcp-main', csp_type: 'gcp', account_info: { project_id: '<PROJECT_ID>' } });
await api('POST', '/api/csp-idp-configs', { name: 'gcp-oidc', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'OIDC',
  config: { issuer_url: '<ISSUER>' } });   // 참고용. GCP OIDC 는 필수 config 키가 없습니다
await api('POST', '/api/roles/csp', {
  cspRoleName: 'gcp-reader', cspType: 'gcp', authMethod: 'OIDC', cspIdpConfigId: <IDP_CONFIG_ID>,
  idpIdentifier: '//iam.googleapis.com/projects/<PROJECT_NUMBER>/locations/global/workloadIdentityPools/<POOL>/providers/<PROVIDER>',
  iamIdentifier: '<SA_EMAIL>'
});
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'gcp', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'OIDC' });
```

- IDP Identifier 는 `//iam.googleapis.com/` 로 시작하는 provider 리소스 이름 전체입니다. STS 교환의 audience 로 쓰입니다.
- IAM Identifier 는 서비스 계정 이메일입니다.

## 6. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials', { workspaceId: '<WORKSPACE_ID>', cspType: 'gcp', authMethod: 'OIDC' });
```

```bash
curl -s "https://oauth2.googleapis.com/tokeninfo?access_token=$TOKEN" | jq '{azp, scope, expires_in}'   # azp = 서비스 계정 uniqueId
curl -s -H "Authorization: Bearer $TOKEN" \
  "https://compute.googleapis.com/compute/v1/projects/<PROJECT_ID>/aggregated/instances?maxResults=10" | jq '.items | length'
```

## 7. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| `invalid_grant ... audience in ID Token [...] does not match` | provider `allowedAudiences` 와 ID 토큰 `aud` 가 다름 | `--allowed-audiences=<OIDC_CLIENT>` |
| `unauthorized_client ... rejected by the attribute condition` | 조건식이 문자열 `aud` 를 처리하지 못함 | 2절의 조건식 |
| `generateAccessToken` 403 `Permission 'iam.serviceAccounts.getAccessToken' denied` | principal 바인딩이 없거나 옛 `sub` 로 되어 있음 | 1절로 현재 `sub` 확인 후 4절 |
| STS `invalid_target` | IDP Identifier 가 provider 리소스 이름 전체가 아님 | `//iam.googleapis.com/projects/<PROJECT_NUMBER>/…/providers/<PROVIDER>` |

## 관련 문서

- [GCP SAML 설정 절차](CSP-Setup-GCP-SAML-ko)
- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)
- [CSP Integration](CSP-Integration)
