# Alibaba Cloud SAML 설정 절차

Keycloak 을 Alibaba Cloud RAM 의 SAML IdP 로 등록하고, mc-iam-manager 가 STS `AssumeRoleWithSAML` 로 임시자격증명을 발급하게 하는 절차입니다.

공통 단계(화면·API 호출 방법, 역할 매핑, 사용자 할당)는 [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)를 따릅니다. Keycloak SAML 클라이언트의 기본 설정은 [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko) 1절과 비슷하며, 이 문서는 Alibaba 에서 다른 값을 적습니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. password grant<br/>(OIDC 클라이언트, 플랫폼 관리자)"| KC["Keycloak realm"]
    IAM -->|"2. token exchange → saml2<br/>(audience = urn:alibaba:cloudcomputing)"| KC
    IAM -->|"3. AssumeRoleWithSAML<br/>(RoleArn, SAMLProviderArn)"| STS["Alibaba STS"]
    STS -.->|"서명 인증서 확인"| SP["RAM SAML Provider<br/>(Keycloak metadata)"]
```

- assertion 은 플랫폼 관리자 세션(`MC_IAM_MANAGER_PLATFORMADMIN_ID`·`PASSWORD`)으로 만듭니다. AWS 의 서비스 계정 방식은 Alibaba 에 아직 없습니다.
- 그래서 Alibaba 에 보이는 세션 이름은 **플랫폼 관리자 계정 이름**입니다(`RoleSessionName` 속성).
- mc-iam-manager 는 Alibaba 에 Role 을 만들지 않습니다.

### 표기

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<OIDC_CLIENT>` | `MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME` |
| `<ALIBABA_ACCOUNT_ID>` | Alibaba Cloud 계정 ID |
| `<SAML_PROVIDER>` | RAM SAML Provider 이름 |
| `<ROLE>` | 사용자용 RAM Role 이름 |
| `<SIGNIN_URL>` | 계정 사이트의 SAML 수신 주소. 국제 사이트 `https://signin.alibabacloud.com/saml-role/sso`, 중국 사이트 `https://signin.aliyun.com/saml-role/sso` |

## 0. 사전 조건

[AWS SAML 구성 절차 0절](CSP-AWS-SAML-Guide-ko#0-사전-조건)과 같습니다.

- Keycloak 기동 옵션 `KC_FEATURES: token-exchange,admin-fine-grained-authz`
- `<OIDC_CLIENT>` 의 Direct access grants ON (플랫폼 관리자 password grant 용)
- mc-iam-manager 환경변수 `MC_IAM_MANAGER_PLATFORMADMIN_ID`·`MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD` 가 실제 계정과 같음

## 1. Alibaba RAM SAML Provider

> **수행 위치: RAM 콘솔** → Identities → SSO → Role-based SSO → SAML

1. `<ISSUER>/protocol/saml/descriptor` 를 XML 로 저장합니다.
2. SAML Provider `<SAML_PROVIDER>` 를 만들고 1번 파일을 올립니다.

```bash
curl -s "<ISSUER>/protocol/saml/descriptor" > kc-descriptor.xml
aliyun ram CreateSAMLProvider --SAMLProviderName <SAML_PROVIDER> \
  --EncodedSAMLMetadataDocument "$(base64 -w0 kc-descriptor.xml)"
```

- ARN 은 `acs:ram::<ALIBABA_ACCOUNT_ID>:saml-provider/<SAML_PROVIDER>` 입니다.
- metadata 에는 Keycloak realm 의 **서명 인증서**가 들어 있습니다. realm 키를 바꾸거나 Keycloak 을 다시 설치하면 metadata 를 다시 올려야 합니다(`UpdateSAMLProvider`).

## 2. 사용자용 RAM Role

신뢰 정책:

```json
{
  "Version": "1",
  "Statement": [{
    "Effect": "Allow",
    "Action": "sts:AssumeRole",
    "Principal": { "Federated": ["acs:ram::<ALIBABA_ACCOUNT_ID>:saml-provider/<SAML_PROVIDER>"] },
    "Condition": { "StringEquals": { "saml:recipient": "<SIGNIN_URL>" } }
  }]
}
```

- `saml:recipient` 는 계정 사이트에 맞춥니다. 3절 Keycloak 클라이언트의 수신 주소와 같아야 합니다.
- 권한은 필요한 만큼만 붙입니다(예: `ReadOnlyAccess`).

## 3. Keycloak SAML 클라이언트 (❌ 설정 API 없음, 수동)

> **수행 위치: Keycloak Admin Console** → realm `<REALM>`. AWS 용 설정 API(`/api/setup/keycloak-saml`)는 Alibaba 를 다루지 않습니다.

### 3-1. 클라이언트

| 항목 | 값 | 이유 |
|---|---|---|
| Client type | SAML | |
| **Client ID** | **`urn:alibaba:cloudcomputing`** | Keycloak 은 Client ID 를 assertion 의 Audience 로 씁니다. Alibaba 는 이 값만 받습니다. 다른 값이면 `Can't find the intended audience` |
| Valid redirect URIs, Master SAML Processing URL (Admin URL) | `<SIGNIN_URL>` | 토큰 교환 assertion 의 `Recipient`. 비우면 `Client requires assertion consumer url set up` |
| Name ID format | `persistent`, Force name ID format ON | |
| Sign documents / Sign assertions | ON / ON (`RSA_SHA256`) | |
| Client signature required | OFF | 서버 간 토큰 교환 |
| Full scope allowed | OFF | |

AWS 용 클라이언트(`urn:amazon:webservices`)가 이미 있으면 그 SAML 설정을 복제하고 Client ID 와 수신 주소만 바꿔도 됩니다.

### 3-2. Mapper 2개

**Client scopes → `urn:alibaba:cloudcomputing-dedicated` → Add mapper → By configuration**

| Mapper type | Attribute name | 값 |
|---|---|---|
| Hardcoded attribute | `https://www.aliyun.com/SAML-Role/Attributes/Role` | `acs:ram::<ALIBABA_ACCOUNT_ID>:role/<ROLE>,acs:ram::<ALIBABA_ACCOUNT_ID>:saml-provider/<SAML_PROVIDER>` |
| User Property | `https://www.aliyun.com/SAML-Role/Attributes/RoleSessionName` | Property `username` |

- `Role` 값은 **Role ARN, Provider ARN** 순서이고 공백이 없어야 합니다.
- 클라이언트 하나에 대상 Role 하나입니다(Hardcoded attribute).
- mc-iam-manager 는 발급 전에 이 클라이언트에 Role mapper(Hardcoded attribute 또는 Role list)가 있는지 확인합니다.

### 3-3. `role_list` scope 제거

**Client scopes** 탭에서 기본 scope `role_list` 를 Remove 합니다. 남겨 두면 realm 역할이 `Role` 속성에 함께 들어가 Alibaba 가 assertion 을 거부할 수 있습니다.

### 3-4. 토큰 교환 권한

[AWS SAML 구성 절차 1-3](CSP-AWS-SAML-Guide-ko#1-3-토큰-교환-권한-oidc_client--saml-클라이언트)과 같습니다. `urn:alibaba:cloudcomputing` 의 Permissions 를 켜고, `token-exchange` permission 에 `<OIDC_CLIENT>` 만 허용하는 Client policy 를 연결합니다.

## 4. mc-iam-manager 등록

> **수행 위치: 브라우저 개발자 도구**

### 4-1. CSP Account, IdP Config

CSP Account 는 [Alibaba OIDC 4-1](CSP-Setup-Alibaba-OIDC-ko#4-1-csp-account)과 같습니다(OIDC 와 같은 계정을 써도 됩니다).

```js
await api('POST', '/api/csp-idp-configs', {
  name: 'alibaba-saml', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'SAML',
  config: { saml_provider_arn: 'acs:ram::<ALIBABA_ACCOUNT_ID>:saml-provider/<SAML_PROVIDER>',
            metadata_url: '<ISSUER>/protocol/saml/descriptor' }
});
```

두 키 모두 참고용입니다. 발급에는 CSP Role 의 IDP Identifier 를 씁니다.

### 4-2. CSP Role

```js
var r = await api('POST', '/api/roles/csp', {
  cspRoleName: '<ROLE>', cspType: 'alibaba', authMethod: 'SAML',
  cspIdpConfigId: <SAML_IDP_CONFIG_ID>,
  idpIdentifier: 'acs:ram::<ALIBABA_ACCOUNT_ID>:saml-provider/<SAML_PROVIDER>',
  iamIdentifier: 'acs:ram::<ALIBABA_ACCOUNT_ID>:role/<ROLE>',
  extendedConfig: { saml_client_id: 'urn:alibaba:cloudcomputing' }
});
// 응답에 extendedConfig.saml_client_id 가 없으면 아래로 다시 넣습니다
await api('PUT', '/api/roles/csp/id/<CSP_ROLE_ID>', {
  cspRoleName: '<ROLE>',
  extendedConfig: { saml_client_id: 'urn:alibaba:cloudcomputing' }
});
```

> **AWS 가 아닌 CSP 는 생성 요청의 `extendedConfig` 가 저장되지 않습니다.** 생성 뒤 `GET /api/roles/csp/id/<CSP_ROLE_ID>` 로 확인하고, 없으면 위 `PUT` 으로 다시 넣습니다. 없으면 발급이 400 `[설정 누락: DB] ... saml_client_id 미등록` 입니다.

- `saml_client_id` 는 3-1 의 Client ID 와 같아야 합니다.

### 4-3. 역할 매핑과 사용자 할당

```js
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'alibaba', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'SAML' });
```

## 5. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials',
  { workspaceId: '<WORKSPACE_ID>', cspType: 'alibaba', authMethod: 'SAML', region: 'ap-northeast-2' });
```

확인 명령은 [Alibaba OIDC 5절](CSP-Setup-Alibaba-OIDC-ko#5-발급과-확인)과 같습니다. `GetCallerIdentity` 의 Arn 끝이 플랫폼 관리자 계정 이름입니다.

## 6. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| STS `Can't find the intended audience` | Keycloak Client ID(=Audience)가 `urn:alibaba:cloudcomputing` 이 아님 | 3-1 Client ID 변경, CSP Role `saml_client_id` 도 같은 값으로 |
| 400 `[설정 누락: DB] ... saml_client_id 미등록` | CSP Role `extendedConfig` 가 비어 있음(생성 시 저장 안 됨) | 4-2 의 `PUT` |
| `[설정 누락: Keycloak] SAML 클라이언트 ... 확인 실패` | 클라이언트가 없거나 Role mapper 가 없음 | 3-1, 3-2 |
| `Client requires assertion consumer url set up` | Admin URL 없음 | 3-1 |
| `Keycloak SAML exchange returned HTTP 403` | 토큰 교환 권한에 `<OIDC_CLIENT>` 없음 | 3-4 |
| `failed to get user token for SAML exchange` | `<OIDC_CLIENT>` Direct access grants OFF, 또는 플랫폼 관리자 환경변수 불일치 | 0절 |
| STS 서명 검증 오류(`InvalidParameter.SAMLResponse` 등) | SAML Provider metadata 의 인증서가 지금 realm 서명 키와 다름 | 1절 metadata 다시 올리기 |
| STS `NoPermission` | Role 신뢰 정책의 Provider ARN, `saml:recipient` 가 다르거나 mapper `Role` 값의 ARN 쌍이 다름 | 2절, 3-2 |

## 7. 운영 점검

- **Keycloak 키 교체·재설치:** SAML Provider metadata 를 다시 올립니다. metadata 의 서명 인증서와 Provider 에 있는 인증서를 비교해 확인합니다.

  ```bash
  curl -s "<ISSUER>/protocol/saml/descriptor" | grep -o '<ds:X509Certificate>[^<]*' | head -1 | cut -c20-60
  aliyun ram GetSAMLProvider --SAMLProviderName <SAML_PROVIDER> | jq -r '.SAMLProvider.EncodedSAMLMetadataDocument' \
    | base64 -d | grep -o '<ds:X509Certificate>[^<]*' | head -1 | cut -c20-60
  ```

- 대상 Role 을 추가하려면 클라이언트와 mapper 를 Role 마다 둡니다(3-2).

## 관련 문서

- [Alibaba Cloud OIDC 설정 절차](CSP-Setup-Alibaba-OIDC-ko)
- [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko)
- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)
- [CSP Integration](CSP-Integration)
