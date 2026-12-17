# GCP SAML 설정 절차

Keycloak 을 GCP Workload Identity Federation(WIF)의 SAML provider 로 등록하고, mc-iam-manager 가 SAML assertion 으로 STS 토큰 교환과 서비스 계정 가장을 해 GCP access token 을 발급하게 하는 절차입니다.

같은 pool 의 OIDC 구성은 [GCP OIDC 설정 절차](CSP-Setup-GCP-OIDC-ko)를 봅니다. Keycloak SAML 클라이언트의 공통 설정은 [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko) 1절과 같고, 이 문서는 GCP 에서 다른 값을 적습니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. password grant<br/>(OIDC 클라이언트, 플랫폼 관리자)"| KC["Keycloak realm"]
    IAM -->|"2. token exchange → saml2<br/>(audience = WIF SAML provider 이름)"| KC
    IAM -->|"3. STS token exchange (saml2)<br/>4. generateAccessToken"| GCP["GCP STS · IAM Credentials"]
    GCP -.->|"서명 인증서 확인"| P["WIF SAML provider<br/>(Keycloak metadata)"]
```

- assertion 은 플랫폼 관리자 세션(`MC_IAM_MANAGER_PLATFORMADMIN_ID`·`PASSWORD`)으로 만듭니다. assertion 의 NameID(= GCP subject)는 **플랫폼 관리자 계정 이름**입니다.
- GCP 는 assertion 의 Audience 가 **WIF SAML provider 리소스 이름 전체**여야 받습니다. Keycloak 토큰 교환은 SAML 클라이언트 ID 를 Audience 로 쓰므로, **클라이언트 ID 를 provider 리소스 이름으로** 만듭니다.
- 발급 전에 CSP Role 의 `extendedConfig.saml_client_id` 와 Keycloak SAML 클라이언트가 있는지 확인합니다(없으면 400). GCP 는 Role 을 assertion 으로 넘기지 않으므로 Role mapper 는 확인하지 않습니다.

### 표기

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<PROJECT_ID>` / `<PROJECT_NUMBER>` | GCP 프로젝트 ID / 번호 |
| `<POOL>` / `<SAML_PROVIDER>` | WIF pool / SAML provider ID (`gcp-` 로 시작할 수 없음) |
| `<SAML_RP>` | `//iam.googleapis.com/projects/<PROJECT_NUMBER>/locations/global/workloadIdentityPools/<POOL>/providers/<SAML_PROVIDER>` |
| `<SA_EMAIL>` | 발급에 쓸 서비스 계정 |
| `<ADMIN_USER>` | 플랫폼 관리자 계정 이름 (`MC_IAM_MANAGER_PLATFORMADMIN_ID`) |

## 0. 사전 조건

[AWS SAML 구성 절차 0절](CSP-AWS-SAML-Guide-ko#0-사전-조건)의 Keycloak 기능(`token-exchange,admin-fine-grained-authz`), `<OIDC_CLIENT>` Direct access grants, 플랫폼 관리자 환경변수와 같습니다.

## 1. GCP WIF SAML provider

```bash
curl -s "<ISSUER>/protocol/saml/descriptor" > kc-descriptor.xml
gcloud iam workload-identity-pools providers create-saml <SAML_PROVIDER> \
  --workload-identity-pool=<POOL> --location=global --project=<PROJECT_ID> \
  --idp-metadata-path=kc-descriptor.xml --attribute-mapping="google.subject=assertion.subject"
```

### Keycloak 서명 키가 바뀌었을 때 (메타데이터 교체)

GCP 는 **새 메타데이터가 기존 서명 키를 하나 이상 포함해야** 받습니다. 바로 올리면 `INVALID_ARGUMENT: The new IDP metadata must contain at lease one non-expired signing key overlapping with the existing metadata` 입니다. 두 번에 나눠 올립니다.

1. 현재 descriptor 에 **옛 서명 `KeyDescriptor` 를 덧붙인** 전환용 XML 을 만들어 `update-saml --idp-metadata-path=transition.xml`
2. 현재 descriptor 만으로 다시 `update-saml --idp-metadata-path=kc-descriptor.xml`

```bash
gcloud iam workload-identity-pools providers describe <SAML_PROVIDER> --workload-identity-pool=<POOL> --location=global \
  --format='value(saml.idpMetadataXml)' > old.xml     # 옛 메타데이터 (전환용 XML 을 만들 때 씀, 백업)
```

## 2. 서비스 계정과 principal 바인딩

권한은 필요한 만큼만 줍니다(예: `roles/compute.viewer`). SAML principal 의 subject 는 플랫폼 관리자 계정 이름입니다.

```bash
PRINCIPAL="principal://iam.googleapis.com/projects/<PROJECT_NUMBER>/locations/global/workloadIdentityPools/<POOL>/subject/<ADMIN_USER>"
for R in roles/iam.workloadIdentityUser roles/iam.serviceAccountTokenCreator; do
  gcloud iam service-accounts add-iam-policy-binding <SA_EMAIL> --member="$PRINCIPAL" --role=$R
done
```

## 3. Keycloak SAML 클라이언트 (❌ 설정 API 없음, 수동)

| 항목 | 값 | 이유 |
|---|---|---|
| Client type | SAML | |
| **Client ID** | **`<SAML_RP>`** | Audience 가 provider 리소스 이름이어야 함. Keycloak 은 슬래시가 든 Client ID 를 허용합니다 |
| Name ID format | `username`, Force name ID format ON | subject = 플랫폼 관리자 계정 이름 |
| Master SAML Processing URL (Admin URL), Valid redirect URIs | `https://sts.googleapis.com/v1/token` | 토큰 교환에 assertion consumer URL 이 필요함 |
| Sign documents / Sign assertions | ON / ON | |
| Client signature required | OFF | |
| Full scope allowed | OFF | |

- **기본 client scope `role_list` 를 제거합니다.** 남겨 두면 realm 역할마다 `Role` 속성이 들어가고, GCP 는 `Duplicate Attributes are not allowed: Role` 로 거부합니다.
- Role mapper 는 필요 없습니다.
- 토큰 교환 권한은 [AWS SAML 구성 절차 1-3](CSP-AWS-SAML-Guide-ko#1-3-토큰-교환-권한-oidc_client--saml-클라이언트)과 같습니다(`<OIDC_CLIENT>` 만 허용하는 client policy).
  - `management/permissions` 를 반복 호출하면 token-exchange permission 이 다시 만들어질 수 있습니다. permission id 를 받은 직후 한 번에 policy 를 연결합니다.

## 4. mc-iam-manager 등록

```js
await api('POST', '/api/csp-idp-configs', { name: 'gcp-saml', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'SAML',
  config: { metadata_url: '<ISSUER>/protocol/saml/descriptor' } });   // 참고용
await api('POST', '/api/roles/csp', {
  cspRoleName: 'gcp-reader-saml', cspType: 'gcp', authMethod: 'SAML', cspIdpConfigId: <SAML_IDP_CONFIG_ID>,
  idpIdentifier: '<SAML_RP>', iamIdentifier: '<SA_EMAIL>',
  extendedConfig: { saml_client_id: '<SAML_RP>' }
});
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'gcp', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'SAML' });
```

- `saml_client_id` 는 3절의 Client ID 와 같은 값입니다. **1.0.0 부터 필수**이고, 없으면 발급이 400 입니다(이전에는 IDP Identifier 를 대신 썼음).
- **버전 차이:** 1.0.0 부터는 생성 요청의 `extendedConfig` 가 저장됩니다. 0.7.x 까지는 생성 뒤 `PUT /api/roles/csp/id/<CSP_ROLE_ID> { cspRoleName, extendedConfig }` 로 다시 넣습니다.

## 5. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials', { workspaceId: '<WORKSPACE_ID>', cspType: 'gcp', authMethod: 'SAML' });
```

확인 명령은 [GCP OIDC 6절](CSP-Setup-GCP-OIDC-ko#6-발급과-확인)과 같습니다.

## 6. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| 400 `[설정 누락: DB] ... saml_client_id 미등록` | CSP Role `extendedConfig.saml_client_id` 없음 | 4절 |
| 400 `[설정 누락: Keycloak] SAML 클라이언트 '…' 확인 실패 … 없음` | Keycloak 에 그 Client ID 가 없음 | 3절 |
| `InvalidGrant: All <AudienceRestriction>s should contain the SAML RP entity ID` | Client ID(=Audience)가 provider 리소스 이름 전체가 아님 | 3절 Client ID 를 `<SAML_RP>` 로 |
| `Duplicate Attributes are not allowed: Role` | `role_list` scope 가 남아 있음 | 3절 |
| `access_denied: Client not allowed to exchange` | 토큰 교환 policy 가 없거나 permission 이 다시 만들어져 연결이 끊김 | 3절, permission 재연결 |
| 서명 검증 실패 | provider 메타데이터 인증서가 지금 realm 서명 키와 다름 | 1절 메타데이터 교체 |
| `generateAccessToken` 403 | subject `<ADMIN_USER>` 바인딩 없음 | 2절 |

## 관련 문서

- [GCP OIDC 설정 절차](CSP-Setup-GCP-OIDC-ko)
- [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko)
- [CSP Integration](CSP-Integration)
