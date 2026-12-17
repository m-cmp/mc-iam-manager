# Tencent Cloud OIDC 설정 절차

Keycloak 을 Tencent Cloud CAM 의 OIDC IdP 로 등록하고, mc-iam-manager 가 STS `AssumeRoleWithWebIdentity` 로 임시자격증명을 발급하게 하는 절차입니다.

공통 단계(화면·API 호출 방법, 역할 매핑, 사용자 할당)는 [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)를 따릅니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. client_credentials<br/>(OIDC 클라이언트, ID 토큰)"| KC["Keycloak realm"]
    IAM -->|"2. AssumeRoleWithWebIdentity<br/>(Authorization: SKIP)"| STS["Tencent STS"]
    STS -.->|"IdentityKey(JWKS)로 서명 확인"| P["CAM OIDC IdP"]
```

- mc-iam-manager 는 OIDC 클라이언트의 서비스 계정으로 **ID 토큰**(`aud` = `<OIDC_CLIENT>`)을 받아 STS 에 보냅니다.
- Tencent STS 의 이 API 는 요청 서명 없이(`Authorization: SKIP`) 호출합니다.
- Tencent 는 issuer 의 JWKS 를 자동으로 읽지 않고, IdP 에 등록한 **IdentityKey(JWKS 사본)** 로 서명을 확인합니다. Keycloak 서명 키가 바뀌면 다시 등록해야 합니다.
- STS 의 `ProviderId` 는 CSP Role IDP Identifier 의 마지막 `/` 뒤 이름(CAM IdP 이름)입니다.
- mc-iam-manager 는 Tencent 에 Role 을 만들지 않습니다.

### 버전 차이

| mc-iam-manager | IdP Config 의 `secret_id`·`secret_key` |
|---|---|
| 0.7.4 까지 | **필요.** 없으면 발급이 `Tencent OIDC requires secret_id and secret_key in CspIdpConfig` 로 실패합니다. STS·CAM 권한이 있는 sub-account 키를 넣습니다(요청에는 쓰이지 않음) |
| [#242](https://github.com/MZC-CSC/mc-iam-manager/pull/242) 반영 버전부터 | **필요 없음.** 넣어도 읽지 않습니다 |

### 표기

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<OIDC_CLIENT>` | `MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME` |
| `<UIN>` | Tencent Cloud 계정 UIN |
| `<APP_ID>` | Tencent Cloud APPID |
| `<IDP_NAME>` | CAM OIDC IdP 이름 |
| `<ROLE>` | 사용자용 CAM Role 이름 |

## 1. Keycloak (확인만)

`<OIDC_CLIENT>` 가 있고 Service accounts 가 켜져 있으면 됩니다([기본 절차 1-1](CSP-Temporary-Credential-Guide-ko#1-1-keycloak-oidc-클라이언트--mc-web-console-화면-없음)).

## 2. Tencent CAM 설정

> **수행 위치: CAM 콘솔** → Identity Providers → Role SSO → OIDC, 또는 `tccli`

### 2-1. IdentityKey 만들기

```bash
curl -s "<ISSUER>/protocol/openid-connect/certs" > jwks.json
jq -r '.keys[] | select(.use=="sig") | .kid' jwks.json   # 서명 키 kid (확인용)
IDENTITY_KEY=$(base64 -w0 jwks.json)
```

- **base64 로 인코딩해야 합니다.** JSON 을 그대로 넣으면 `identityKey not json` 으로 거부됩니다.

### 2-2. OIDC IdP

| 항목 | 값 |
|---|---|
| Name | `<IDP_NAME>` |
| IdentityUrl | `<ISSUER>` |
| ClientId | `<OIDC_CLIENT>` (ID 토큰의 `aud`. Access 토큰의 `aud` 가 아님) |
| IdentityKey | 2-1 의 `$IDENTITY_KEY` |

```bash
tccli cam CreateOIDCConfig --Name <IDP_NAME> --IdentityUrl <ISSUER> \
  --ClientId '["<OIDC_CLIENT>"]' --IdentityKey "$IDENTITY_KEY"
```

IdP ARN 은 `qcs::cam::uin/<UIN>:oidc-provider/<IDP_NAME>` 입니다.

### 2-3. 사용자용 CAM Role

신뢰 정책:

```json
{
  "version": "2.0",
  "statement": [{
    "action": "name/sts:AssumeRoleWithWebIdentity",
    "effect": "allow",
    "principal": { "federated": ["qcs::cam::uin/<UIN>:oidc-provider/<IDP_NAME>"] }
  }]
}
```

- `action` 은 정확히 `name/sts:AssumeRoleWithWebIdentity` 입니다. `name/sts:AssumeRole` 이면 `UnauthorizedOperation` 입니다.
- 권한은 필요한 만큼만 붙입니다(예: `ReadOnlyAccess`).
- Role ARN 은 `qcs::cam::uin/<UIN>:roleName/<ROLE>` 입니다.

## 3. mc-iam-manager 등록

> **수행 위치: 브라우저 개발자 도구**

### 3-1. CSP Account

```js
await api('POST', '/api/csp-accounts', {
  name: 'tencent-main', csp_type: 'tencent',
  account_info: { app_id: '<APP_ID>', account_id: '<UIN>', region: 'ap-seoul' }
});
```

`app_id` 는 필수, `region` 은 선택입니다(없으면 `ap-seoul`).

### 3-2. IdP Config

```js
// #242 반영 버전부터
await api('POST', '/api/csp-idp-configs', {
  name: 'tencent-oidc', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'OIDC',
  config: { issuer_url: '<ISSUER>' }
});
// 0.7.4 까지는 config 에 secret_id, secret_key 도 넣습니다
```

### 3-3. CSP Role

```js
await api('POST', '/api/roles/csp', {
  cspRoleName: '<ROLE>', cspType: 'tencent', authMethod: 'OIDC',
  cspIdpConfigId: <IDP_CONFIG_ID>,
  idpIdentifier: 'qcs::cam::uin/<UIN>:oidc-provider/<IDP_NAME>',
  iamIdentifier: 'qcs::cam::uin/<UIN>:roleName/<ROLE>'
});
```

- Tencent 는 IdP Config 가 연결돼야 발급할 수 있습니다(기본 인증방식 없음). 응답의 `cspIdpConfigId` 가 비어 있으면 `PUT /api/roles/csp/id/<CSP_ROLE_ID>` 로 넣습니다.

### 3-4. 역할 매핑과 사용자 할당

```js
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'tencent', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'OIDC' });
```

## 4. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials',
  { workspaceId: '<WORKSPACE_ID>', cspType: 'tencent', authMethod: 'OIDC', region: 'ap-seoul' });
```

발급받은 임시 키로 확인합니다(키는 화면 캡처·채팅에 붙이지 않습니다).

```bash
export TENCENTCLOUD_SECRET_ID=... TENCENTCLOUD_SECRET_KEY=... TENCENTCLOUD_SESSION_TOKEN=...
tccli sts GetCallerIdentity                         # Type CAMRole, Arn 에 <ROLE>
tccli cvm DescribeInstances --region ap-seoul --Limit 1
unset TENCENTCLOUD_SECRET_ID TENCENTCLOUD_SECRET_KEY TENCENTCLOUD_SESSION_TOKEN
```

## 5. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| `Tencent OIDC requires secret_id and secret_key in CspIdpConfig` | 0.7.4 까지의 동작 | IdP Config 에 키를 넣거나 #242 반영 버전 사용 |
| STS `InvalidParameter.WebIdentityTokenError`, 서명·`kid` 관련 오류 | IdentityKey 가 지금 Keycloak JWKS 와 다름(Keycloak 키 교체·재설치) | 2-1 로 다시 만들어 `UpdateOIDCConfig` |
| `identity no exist` | IDP Identifier 의 마지막 이름이 CAM IdP 이름과 다름 | 3-3 |
| `aud` 관련 오류 | IdP ClientId 가 ID 토큰 `aud` 와 다름 | 2-2 ClientId 를 `<OIDC_CLIENT>` 로 |
| STS `UnauthorizedOperation` | Role 신뢰 정책 `action` 이 다르거나 federated ARN 이 다름 | 2-3 |
| `unsupported auth method` | CSP Role 에 IdP Config 가 연결되지 않음 | 3-3 |

## 6. 운영 점검

**Keycloak 키 교체·재설치 뒤에는 IdentityKey 를 다시 등록합니다.** 등록된 kid 와 지금 kid 를 비교합니다.

```bash
curl -s "<ISSUER>/protocol/openid-connect/certs" | jq -r '.keys[] | select(.use=="sig") | .kid'
tccli cam DescribeOIDCConfig --Name <IDP_NAME> | jq -r '.IdentityKey' | base64 -d | jq -r '.keys[] | select(.use=="sig") | .kid'
# 다르면
tccli cam UpdateOIDCConfig --Name <IDP_NAME> --IdentityUrl <ISSUER> \
  --ClientId '["<OIDC_CLIENT>"]' --IdentityKey "$(curl -s <ISSUER>/protocol/openid-connect/certs | base64 -w0)"
```

## 관련 문서

- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)
- [CSP Integration](CSP-Integration)
