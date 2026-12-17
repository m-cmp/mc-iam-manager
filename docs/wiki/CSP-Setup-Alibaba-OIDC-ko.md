# Alibaba Cloud OIDC 설정 절차

Keycloak 을 Alibaba Cloud RAM 의 OIDC IdP 로 등록하고, mc-iam-manager 가 STS `AssumeRoleWithOIDC` 로 임시자격증명을 발급하게 하는 절차입니다.

> **검증 상태:** 3·4절의 지문 절차(체인 마지막 인증서)는 원인 분석과 공식 문서로 정한 것이며, 이 절차로 다시 등록한 뒤의 발급 검증은 아직 하지 않았습니다. 나머지 단계는 실제 환경에서 확인했습니다.

공통 단계(화면·API 호출 방법, 역할 매핑, 사용자 할당)는 [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)를 따릅니다. 이 문서는 Alibaba OIDC 에서 다른 부분만 적습니다.

## 개요

```mermaid
flowchart LR
    IAM["mc-iam-manager"] -->|"1. client_credentials<br/>(OIDC 클라이언트, ID 토큰)"| KC["Keycloak realm"]
    IAM -->|"2. AssumeRoleWithOIDC<br/>(RoleArn, OIDCProviderArn, ID 토큰)"| STS["Alibaba STS"]
    STS -.->|"issuer TLS 인증서 지문 확인<br/>aud·iss 확인"| P["RAM OIDC Provider"]
```

- mc-iam-manager 는 OIDC 클라이언트(`<OIDC_CLIENT>`)의 서비스 계정으로 **ID 토큰**을 받습니다. ID 토큰의 `aud` 는 `<OIDC_CLIENT>` 입니다.
- Alibaba STS 는 토큰 서명뿐 아니라 **issuer HTTPS 인증서의 지문**을 Provider 에 등록된 값과 비교합니다.
- mc-iam-manager 는 Alibaba 에 Role 을 만들지 않습니다. Provider 와 Role 은 RAM 콘솔에서 만듭니다.
- STS 세션 이름은 `mciam-<unix-time>` 입니다.

### 표기

| 표기 | 뜻 |
|---|---|
| `<KC_DOMAIN>` | Keycloak 공개 도메인 |
| `<REALM>` | Keycloak realm |
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` (토큰의 `iss` 와 정확히 같아야 함) |
| `<OIDC_CLIENT>` | `MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME` |
| `<ALIBABA_ACCOUNT_ID>` | Alibaba Cloud 계정 ID |
| `<PROVIDER>` | RAM OIDC Provider 이름 |
| `<ROLE>` | 사용자용 RAM Role 이름 (`mciam-` 접두사 권장) |

## 1. Keycloak (확인만)

- `<OIDC_CLIENT>` 가 있고 Service accounts 가 켜져 있으면 됩니다. Alibaba OIDC 를 위해 따로 만들 것은 없습니다. 클라이언트 준비는 [기본 절차 1-1](CSP-Temporary-Credential-Guide-ko#1-1-keycloak-oidc-클라이언트--mc-web-console-화면-없음) 을 따릅니다.
- `<ISSUER>/.well-known/openid-configuration` 의 `issuer` 가 `<ISSUER>` 와 같은지 확인합니다.

## 2. 지문 구하기

Alibaba 가 요구하는 값은 issuer 서버 인증서 체인의 **마지막 인증서**(루트 쪽 CA) SHA1 지문입니다.

```bash
KC_DOMAIN=<KC_DOMAIN>
echo | openssl s_client -showcerts -servername $KC_DOMAIN -connect $KC_DOMAIN:443 2>/dev/null \
  | awk '/-----BEGIN CERTIFICATE-----/{buf=""} {buf=buf $0 "\n"} /-----END CERTIFICATE-----/{last=buf} END{printf "%s", last}' \
  | openssl x509 -noout -fingerprint -sha1 | cut -d= -f2 | tr -d ':' | tr 'A-F' 'a-f'
```

> **`-showcerts` 없이 `openssl s_client ... | openssl x509 -fingerprint` 로 구하면 안 됩니다.** 그 명령은 첫 인증서(서버 인증서, leaf)의 지문을 줍니다. Let's Encrypt 처럼 서버 인증서를 90일마다 갱신하는 환경에서는 갱신하는 날부터 발급이 `PublicKeyFingerprintMismatch` 로 실패합니다.

- 콘솔이 Issuer URL 로 지문을 자동으로 채우기도 합니다. 채워진 값이 위 명령 결과와 같은지 확인합니다.
- 체인 구성은 인증서 발급 기관이 바꿀 수 있습니다. 대비하려면 체인의 상위 CA 지문을 하나 더 등록해 둡니다(최대 5개).

## 3. Alibaba RAM 설정

> **수행 위치: RAM 콘솔** → Identities → SSO → Role-based SSO → OIDC, 또는 Alibaba Cloud CLI

### 3-1. OIDC Provider

| 항목 | 값 |
|---|---|
| IdP 이름 | `<PROVIDER>` |
| Issuer URL | `<ISSUER>` |
| Client ID | `<OIDC_CLIENT>` (ID 토큰의 `aud`) |
| Fingerprint | 2절 결과 |

```bash
aliyun ram CreateOIDCProvider --OIDCProviderName <PROVIDER> \
  --IssuerUrl <ISSUER> --ClientIds <OIDC_CLIENT> --Fingerprints <FINGERPRINT>
```

- **같은 Issuer URL 로는 Provider 를 하나만 만들 수 있습니다**(`EntityAlreadyExists.OIDCProvider.Url`). 이미 있으면 새로 만들지 말고 그 Provider 에 지문이나 Client ID 를 추가합니다.
- ARN 은 `acs:ram::<ALIBABA_ACCOUNT_ID>:oidc-provider/<PROVIDER>` 입니다.

### 3-2. 사용자용 RAM Role

신뢰 정책:

```json
{
  "Version": "1",
  "Statement": [{
    "Effect": "Allow",
    "Action": "sts:AssumeRole",
    "Principal": { "Federated": ["acs:ram::<ALIBABA_ACCOUNT_ID>:oidc-provider/<PROVIDER>"] },
    "Condition": { "StringEquals": {
      "oidc:aud": ["<OIDC_CLIENT>"],
      "oidc:iss": ["<ISSUER>"]
    } }
  }]
}
```

- 권한은 필요한 만큼만 붙입니다(예: `ReadOnlyAccess`). `AdministratorAccess` 같은 넓은 권한을 사용자용 Role 에 주지 않습니다.
- Role ARN 은 `acs:ram::<ALIBABA_ACCOUNT_ID>:role/<ROLE>` 입니다. RAM 은 ARN 의 Role 이름을 소문자로 바꿔 보여 줄 수 있으니 콘솔에 표시된 ARN 을 그대로 씁니다.

## 4. mc-iam-manager 등록

> **수행 위치: 브라우저 개발자 도구** ([사용법](CSP-Temporary-Credential-Guide-ko#개발자-도구에서-api-호출하기))

### 4-1. CSP Account

```js
await api('POST', '/api/csp-accounts', {
  name: 'alibaba-main', csp_type: 'alibaba',
  account_info: { account_id: '<ALIBABA_ACCOUNT_ID>', region: 'ap-northeast-2' }
});
```

`account_id` 는 필수, `region` 은 선택입니다(없으면 `ap-northeast-2`).

### 4-2. IdP Config

```js
await api('POST', '/api/csp-idp-configs', {
  name: 'alibaba-oidc', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'OIDC',
  config: { audience: '<OIDC_CLIENT>', issuer_url: '<ISSUER>' }
});
```

| `config` 키 | 용도 |
|---|---|
| `audience` | STS 요청의 `OIDCTokenAudience`. ID 토큰 `aud` 와 같아야 함 |
| `issuer_url` | 참고용 |

### 4-3. CSP Role

```js
var r = await api('POST', '/api/roles/csp', {
  cspRoleName: '<ROLE>', cspType: 'alibaba', authMethod: 'OIDC',
  cspIdpConfigId: <IDP_CONFIG_ID>,
  idpIdentifier: 'acs:ram::<ALIBABA_ACCOUNT_ID>:oidc-provider/<PROVIDER>',
  iamIdentifier: 'acs:ram::<ALIBABA_ACCOUNT_ID>:role/<ROLE>'
});
```

- IDP Identifier = OIDC Provider ARN, IAM Identifier = RAM Role ARN.
- 응답의 `cspIdpConfigId` 가 비어 있으면 `PUT /api/roles/csp/id/<CSP_ROLE_ID>` 로 다시 넣습니다([기본 절차 5-3](CSP-Temporary-Credential-Guide-ko#5-3-화면에서-입력할-수-없는-값--화면-없음--api로)).

### 4-4. 역할 매핑과 사용자 할당

```js
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'alibaba', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'OIDC' });
```

사용자 할당은 [기본 절차 6-2](CSP-Temporary-Credential-Guide-ko#6-2-사용자에게-워크스페이스-역할-할당) 와 같습니다.

## 5. 발급과 확인

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials',
  { workspaceId: '<WORKSPACE_ID>', cspType: 'alibaba', authMethod: 'OIDC', region: 'ap-northeast-2' });
```

발급받은 값으로 확인합니다(키는 화면 캡처·채팅에 붙이지 않습니다).

```bash
aliyun configure set --profile mciam-check --mode StsToken --region ap-northeast-2 \
  --access-key-id "$AK" --access-key-secret "$SK" --sts-token "$TOKEN"
aliyun --profile mciam-check sts GetCallerIdentity      # Arn: acs:ram::<ALIBABA_ACCOUNT_ID>:assumed-role/<ROLE>/mciam-<unix-time>
aliyun --profile mciam-check ecs DescribeRegions        # Role 권한 안의 호출
aliyun configure delete --profile mciam-check           # 끝나면 지움
```

## 6. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| 발급 500, STS `PublicKeyFingerprintMismatch` | Provider 의 지문이 지금 issuer 인증서 체인과 맞지 않음. 대개 서버 인증서(leaf) 지문을 등록해 두었다가 인증서가 갱신된 경우 | 2절 명령으로 지문을 구해 **기존 Provider 에 추가**(`AddFingerprintToOIDCProvider`). 새 지문으로 발급을 확인하고 하루 이상 지난 뒤 옛 지문을 지움. Provider 를 새로 만들 수는 없음(같은 URL) |
| `EntityAlreadyExists.OIDCProvider.Url` | 같은 Issuer URL 의 Provider 가 이미 있음 | 기존 Provider 를 씀 |
| STS `AuthenticationFail.OIDCToken.*`, `aud` 관련 오류 | Provider Client ID·Role `oidc:aud`·IdP Config `audience` 가 ID 토큰 `aud` 와 다름 | 세 값을 모두 `<OIDC_CLIENT>` 로 |
| `iss` 관련 오류 | Issuer URL 이 토큰 `iss` 와 한 글자라도 다름(`/auth` 경로, 끝의 `/`) | 1절의 `issuer` 값을 그대로 씀 |
| STS `NoPermission` / `EntityNotExist.Role` | Role 신뢰 정책의 Provider ARN 이 다르거나 Role ARN 오타 | 3-2, 4-3 |
| Role 권한 밖 API 가 `Forbidden` | 정상. Role 에 붙인 정책 범위 | 필요한 정책만 추가 |

## 7. 운영 점검

- **인증서 갱신:** 지문을 체인 마지막 인증서로 등록했으면 서버 인증서 갱신에는 영향이 없습니다. 인증서 발급 기관이 체인을 바꿀 때만 지문을 추가합니다.
- **점검 명령:** 2절 결과가 Provider 의 지문 목록에 있는지 비교합니다.

  ```bash
  aliyun ram GetOIDCProvider --OIDCProviderName <PROVIDER> | jq -r '.OIDCProvider.Fingerprints'
  ```

- **Keycloak 키 교체:** 서명 키는 Alibaba 가 issuer 의 JWKS 를 읽어 확인하므로 따로 할 일이 없습니다.

## 관련 문서

- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko): 공통 단계
- [Alibaba Cloud SAML 설정 절차](CSP-Setup-Alibaba-SAML-ko)
- [CSP Integration](CSP-Integration)
- Alibaba Cloud 문서: [Manage an OIDC IdP](https://www.alibabacloud.com/help/en/ram/manage-an-oidc-idp), [Obtain the fingerprint of an OIDC IdP](https://www.alibabacloud.com/help/en/ram/obtain-oidc-idp-fingerprints-through-openssl)
