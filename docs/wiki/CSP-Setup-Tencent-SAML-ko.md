# Tencent Cloud SAML 설정 절차

Keycloak 을 Tencent Cloud CAM 의 SAML IdP 로 등록하고, mc-iam-manager 가 STS `AssumeRoleWithSAML` 로 임시자격증명을 발급하게 하는 절차입니다.

OIDC 구성은 [Tencent Cloud OIDC 설정 절차](CSP-Setup-Tencent-OIDC-ko)를 봅니다. Keycloak SAML 클라이언트의 공통 설정은 [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko) 1절과 같고, 이 문서는 Tencent 에서 다른 값을 적습니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. password grant<br/>(OIDC 클라이언트, 플랫폼 관리자)"| KC["Keycloak realm"]
    IAM -->|"2. token exchange → saml2<br/>(audience = SAML 클라이언트 ID)"| KC
    IAM -->|"3. AssumeRoleWithSAML<br/>(Authorization: SKIP)"| STS["Tencent STS"]
    STS -.->|"서명 인증서 확인"| P["CAM SAML provider<br/>(Keycloak metadata)"]
```

- assertion 은 플랫폼 관리자 세션으로 만듭니다.
- STS 호출은 요청 서명 없이(`Authorization: SKIP`) 하고, 리전은 `X-TC-Region` 헤더로 보냅니다.
- 발급 전에 확인하는 것(없으면 400)
  - CSP Role 의 `extendedConfig.saml_client_id`
  - Keycloak SAML 클라이언트
  - 그 클라이언트의 Role mapper
- mc-iam-manager 는 Tencent 에 Role 을 만들지 않습니다.

### 버전 차이

| mc-iam-manager | 동작 |
|---|---|
| 0.7.x 까지 | IdP Config 에 `secret_id`·`secret_key`(장기 API 키)가 없으면 `Tencent SAML requires secret_id and secret_key in CspIdpConfig`. `saml_client_id` 가 없으면 IDP Identifier 를 Audience 로 대신 씀. 생성 요청의 `extendedConfig` 가 저장되지 않아 생성 뒤 `PUT` 필요 |
| 1.0.0 부터 | 장기 키 불필요(넣어도 읽지 않음). `saml_client_id` 필수(사전 확인 400). 생성 요청의 `extendedConfig` 저장 |

### 표기

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<UIN>` / `<APP_ID>` | Tencent Cloud 계정 UIN / APPID |
| `<SAML_PROVIDER>` | CAM SAML provider 이름 |
| `<ROLE>` | 사용자용 CAM Role 이름 |
| `<SAML_CLIENT>` | Keycloak SAML 클라이언트 ID (예: `urn:tencent:cloud:saml`) |

## 0. 사전 조건

[AWS SAML 구성 절차 0절](CSP-AWS-SAML-Guide-ko#0-사전-조건)과 같습니다(Keycloak 기능, `<OIDC_CLIENT>` Direct access grants, 플랫폼 관리자 환경변수).

## 1. CAM SAML provider

메타데이터는 **base64 로 인코딩**해서 보냅니다. XML 을 그대로 보내면 `InvalidParameterValue.MetadataError` 입니다.

```bash
curl -s "<ISSUER>/protocol/saml/descriptor" > kc-descriptor.xml
tccli cam CreateSAMLProvider --Name <SAML_PROVIDER> --Description "Keycloak SAML" \
  --SAMLMetadataDocument "$(base64 -w0 kc-descriptor.xml)"
# Keycloak 서명 키를 바꾼 뒤
tccli cam UpdateSAMLProvider --Name <SAML_PROVIDER> --SAMLMetadataDocument "$(base64 -w0 kc-descriptor.xml)"
```

provider ARN 은 `qcs::cam::uin/<UIN>:saml-provider/<SAML_PROVIDER>` 입니다.

## 2. 사용자용 CAM Role

```json
{
  "version": "2.0",
  "statement": [{
    "action": "name/sts:AssumeRoleWithSAML",
    "effect": "allow",
    "principal": { "federated": ["qcs::cam::uin/<UIN>:saml-provider/<SAML_PROVIDER>"] }
  }]
}
```

- `action` 은 정확히 `name/sts:AssumeRoleWithSAML` 입니다.
- 권한은 필요한 만큼만 붙입니다(예: `ReadOnlyAccess`). Role ARN 은 `qcs::cam::uin/<UIN>:roleName/<ROLE>` 입니다.

## 3. Keycloak SAML 클라이언트 (❌ 설정 API 없음, 수동)

| 항목 | 값 |
|---|---|
| Client type | SAML |
| Client ID | `<SAML_CLIENT>` (예: `urn:tencent:cloud:saml`) |
| Master SAML Processing URL (Admin URL), Valid redirect URIs | Tencent SAML 로그인 주소 (예: 국제 사이트 `https://www.tencentcloud.com/login/saml`) |
| Name ID format | `persistent` |
| Sign documents / Sign assertions | ON / ON |
| Client signature required | OFF |
| Full scope allowed | OFF |

Mapper (Client scopes → `<SAML_CLIENT>-dedicated`):

| Mapper type | Attribute name | 값 |
|---|---|---|
| Hardcoded attribute | `https://cloud.tencent.com/SAML/Attributes/Role` | `qcs::cam::uin/<UIN>:roleName/<ROLE>,qcs::cam::uin/<UIN>:saml-provider/<SAML_PROVIDER>` (Role ARN, provider ARN 순서, 공백 없음) |
| User Property | `https://cloud.tencent.com/SAML/Attributes/RoleSessionName` | Property `username` |

- 기본 client scope `role_list` 를 제거합니다(같은 이름 속성이 여러 개 들어가지 않게).
- 토큰 교환 권한은 [AWS SAML 구성 절차 1-3](CSP-AWS-SAML-Guide-ko#1-3-토큰-교환-권한-oidc_client--saml-클라이언트)과 같습니다.

## 4. mc-iam-manager 등록

```js
await api('POST', '/api/csp-accounts', { name: 'tencent-main', csp_type: 'tencent',
  account_info: { app_id: '<APP_ID>', account_id: '<UIN>', region: 'ap-seoul' } });
await api('POST', '/api/csp-idp-configs', { name: 'tencent-saml', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'SAML',
  config: { saml_provider_arn: 'qcs::cam::uin/<UIN>:saml-provider/<SAML_PROVIDER>' } });   // 참고용
await api('POST', '/api/roles/csp', {
  cspRoleName: '<ROLE>', cspType: 'tencent', authMethod: 'SAML', cspIdpConfigId: <SAML_IDP_CONFIG_ID>,
  idpIdentifier: 'qcs::cam::uin/<UIN>:saml-provider/<SAML_PROVIDER>',
  iamIdentifier: 'qcs::cam::uin/<UIN>:roleName/<ROLE>',
  extendedConfig: { saml_client_id: '<SAML_CLIENT>' }
});
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'tencent', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'SAML' });
```

0.7.x 에서는 위 버전 차이 표대로 IdP Config 에 장기 키를 넣고, 생성 뒤 `PUT` 으로 `extendedConfig` 를 다시 넣습니다.

## 5. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials', { workspaceId: '<WORKSPACE_ID>', cspType: 'tencent', authMethod: 'SAML' });
```

확인 명령은 [Tencent OIDC 4절](CSP-Setup-Tencent-OIDC-ko#4-발급과-확인)과 같습니다(`GetCallerIdentity` → Type `CAMRole`).

## 6. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| 400 `[설정 누락: DB] ... saml_client_id 미등록` | CSP Role `extendedConfig.saml_client_id` 없음 | 4절 |
| 400 `[설정 누락: Keycloak] ... 없음` / `Role attribute mapper 없음` | Keycloak 클라이언트·mapper 없음 | 3절 |
| `Tencent SAML requires secret_id and secret_key in CspIdpConfig` | 0.7.x 동작 | IdP Config 에 키를 넣거나 1.0.0 이상 사용 |
| STS 서명·assertion 검증 오류 | provider 메타데이터 인증서가 지금 realm 서명 키와 다름 | 1절 `UpdateSAMLProvider` |
| `UnauthorizedOperation` | Role 신뢰 정책 action·provider 가 다르거나 mapper `Role` 값의 ARN 쌍이 다름 | 2절, 3절 |

## 관련 문서

- [Tencent Cloud OIDC 설정 절차](CSP-Setup-Tencent-OIDC-ko)
- [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko)
- [CSP Integration](CSP-Integration)
