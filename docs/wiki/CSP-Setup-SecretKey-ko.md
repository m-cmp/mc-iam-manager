# SECRET_KEY 장기 자격증명 설정 절차

`SECRET_KEY` 방식은 STS 를 부르지 않고, IdP Config 에 저장한 **장기 자격증명**을 CSP 고유 형식으로 돌려줍니다. 클라우드 연결 등록(예: cb-tumblebug credential)에 그대로 쓰기 위한 방식입니다.

> 장기 키가 IdP Config 에 그대로 저장되고 응답으로 나갑니다. 권한을 최소로 둔 전용 키를 쓰고, 발급 권한(역할 매핑)을 꼭 필요한 역할에만 줍니다.

## 지원 범위

| CSP | IdP Config 저장 | 실계정 검증 |
|---|---|---|
| alibaba, tencent, ncp, gcp, azure, nhn | 가능 | 검증함 |
| kt, openstack | 가능 | **실계정 미검증**(단위 테스트만) |
| ibm | 가능(키 한 쌍) | 응답에 `credential` 없음 |
| aws | **저장 불가**(1.0.0 부터). aws 는 OIDC 또는 SAML 을 씁니다 | — |

## 1. IdP Config `config` 키와 응답 `credential` 키

`credential` 키 이름은 cb-tumblebug credential 키와 같습니다.

| CSP | `config` 필수 키 | 응답 `credential` 키 |
|---|---|---|
| alibaba | `access_key_id`, `secret_access_key` | `AccessKeyId`, `AccessKeySecret` |
| tencent | `access_key_id`, `secret_access_key` | `SecretId`, `SecretKey` |
| ncp | `access_key_id`, `secret_access_key` | `ncloud_access_key`, `ncloud_secret_key` |
| gcp | `service_account_key_json` (서비스 계정 JSON 키 전체. `client_email`, `private_key`, `project_id` 필수) | `client_id`, `client_email`, `private_key_id`, `private_key`, `project_id` |
| azure | `tenant_id`, `client_id`, `client_secret`, `subscription_id` | `tenantId`, `clientId`, `clientSecret`, `subscriptionId` |
| nhn | `identity_endpoint`, `username`, `password`, `domain_name`, `tenant_id` | `IdentityEndpoint`, `Username`, `Password`, `DomainName`, `TenantId` |
| kt, openstack | `identity_endpoint`, `username`, `password`, `domain_name`, `project_id` | `IdentityEndpoint`, `Username`, `Password`, `DomainName`, `ProjectID` |
| ibm | `access_key_id`, `secret_access_key` | (없음) |

- 키 한 쌍 CSP(alibaba, tencent, ncp, ibm)는 응답의 `accessKeyId`·`secretAccessKey` 도 채웁니다.
- 필수 키가 빠지거나 gcp JSON 이 잘못되면 IdP Config 생성·`config` 수정이 400 입니다. 메시지에 필수 키와 빠진 키가 나옵니다.

### cb-tumblebug credentials 값을 옮길 때

| CSP | IAM `config` 키 ← cb-tumblebug 키 |
|---|---|
| alibaba | `access_key_id` ← `AccessKeyId`, `secret_access_key` ← `AccessKeySecret` |
| tencent | `access_key_id` ← `SecretId`, `secret_access_key` ← `SecretKey` |
| ncp | `access_key_id` ← `ncloud_access_key`, `secret_access_key` ← `ncloud_secret_key` |
| azure | `tenant_id` ← `tenantId`, `client_id` ← `clientId`, `client_secret` ← `clientSecret`, `subscription_id` ← `subscriptionId` |
| nhn | `identity_endpoint` ← `IdentityEndpoint`, `username` ← `Username`, `password` ← `Password`, `domain_name` ← `DomainName`, `tenant_id` ← `TenantId` |
| gcp | 아래 JSON 으로 만들어 `service_account_key_json` 에 |

```json
{"type":"service_account","project_id":"<project_id>","private_key_id":"<private_key_id>",
 "private_key":"-----BEGIN PRIVATE KEY-----\n…\n-----END PRIVATE KEY-----\n",
 "client_email":"<client_email>","client_id":"<client_id>","token_uri":"https://oauth2.googleapis.com/token"}
```

- credentials YAML 의 `private_key` 는 줄바꿈이 **문자열 `\n`** 으로 들어 있는 경우가 많습니다. 실제 줄바꿈으로 바꾼 뒤 JSON 으로 만들어야 합니다(그러면 JSON 안에서 `\n` 이스케이프가 됩니다). 문자열 `\n` 이 그대로 남으면 키를 읽을 수 없습니다.
- S3 용 키(`S3AccessKey`, `S3SecretKey`)는 넣지 않습니다.

## 2. 등록 순서

> **수행 위치: 브라우저 개발자 도구** ([사용법](CSP-Temporary-Credential-Guide-ko#개발자-도구에서-api-호출하기))

```js
// 1) CSP 계정 (ncp·nhn·kt·openstack 은 account_info 검사가 없음)
await api('POST', '/api/csp-accounts', { name: 'nhn-main', csp_type: 'nhn', account_info: {} });
// 2) SECRET_KEY IdP Config
await api('POST', '/api/csp-idp-configs', { name: 'nhn-secret', csp_account_id: <CSP_ACCOUNT_ID>, auth_method: 'SECRET_KEY',
  config: { identity_endpoint: '<…>', username: '<…>', password: '<…>', domain_name: '<…>', tenant_id: '<…>' } });
// 3) CSP Role (identifier 는 쓰지 않음)
await api('POST', '/api/roles/csp', { cspRoleName: 'nhn-secret', cspType: 'nhn', authMethod: 'SECRET_KEY', cspIdpConfigId: <IDP_CONFIG_ID> });
// 4) 역할 매핑
await api('POST', '/api/roles/csp-roles', { roleId: '<ROLE_ID>', cspType: 'nhn', cspRoleId: '<CSP_ROLE_ID>', authMethod: 'SECRET_KEY' });
```

- **버전 차이:** 1.0.0 부터는 CSP Role 의 IDP·IAM Identifier 가 비어 있어도 매핑됩니다. readiness 도 문제로 보지 않습니다. 0.7.x 까지는 매핑이 `cannot be mapped: idp_identifier is empty; iam_identifier is empty` 로 400 이므로, 아무 설명용 값(예: idp `nhn-secret`, iam `secret-key`)을 넣어야 합니다.

## 3. 발급

```js
var cred = await api('POST', '/api/workspaces/temporary-credentials', { workspaceId: '<WORKSPACE_ID>', cspType: 'nhn', authMethod: 'SECRET_KEY' });
// cred.authMethod === 'SECRET_KEY', cred.longLived === true, cred.credential = { IdentityEndpoint, Username, ... }
```

- **버전 차이:** 1.0.0 부터 응답에 `credential`, `authMethod`, `longLived` 가 있고 `expiration` 키는 없습니다(만료 없음).
  - 0.7.x 까지는 `credential`·`authMethod`·`longLived` 가 없고, `expiration` 이 `0001-01-01T00:00:00Z` 로 나갑니다.
  - 0.7.x 는 `access_key_id`·`secret_access_key` 만 읽어서 gcp·azure·nhn 형식의 Config 는 500 입니다.

## 4. 받은 값 확인

키 값은 화면 캡처·채팅·티켓에 붙이지 않습니다.

| CSP | 확인 방법 |
|---|---|
| alibaba | 환경변수 `ALIBABA_CLOUD_ACCESS_KEY_ID`·`ALIBABA_CLOUD_ACCESS_KEY_SECRET` 로 `aliyun sts GetCallerIdentity` |
| tencent | `TENCENTCLOUD_SECRET_ID`·`TENCENTCLOUD_SECRET_KEY` 로 `tccli sts GetCallerIdentity` |
| ncp | `GET https://ncloud.apigw.ntruss.com/vserver/v2/getServerInstanceList?responseFormatType=json`. 헤더 `x-ncp-apigw-timestamp`, `x-ncp-iam-access-key`, `x-ncp-apigw-signature-v2` = base64(HMAC-SHA256(secret, `GET <uri>\n<timestamp>\n<access key>`)) |
| gcp | 서비스 계정 JSON 으로 `gcloud auth activate-service-account --key-file=…` 후 `gcloud compute instances list`, 또는 JWT(RS256) → `oauth2.googleapis.com/token` |
| azure | `az login --service-principal -u <clientId> -p <clientSecret> --tenant <tenantId>` 후 `az group list` |
| nhn | `POST <IdentityEndpoint>/tokens` (v2.0, `tenantId` + `passwordCredentials`) 로 토큰 발급 |

## 5. aws 는 저장 불가

aws 는 OIDC·SAML 로 임시자격증명을 받으므로 1.0.0 부터 aws SECRET_KEY IdP Config 를 저장하지 못하게 막았습니다.

- 생성, 그리고 기존 aws SECRET_KEY Config 의 `config` 수정은 400 `aws does not use SECRET_KEY; use an OIDC or SAML IdP config for aws` 입니다.
- 이미 저장돼 있던 aws SECRET_KEY Config 는 발급·readiness 가 그대로 동작합니다. 비활성화·이름·설명 변경·삭제는 됩니다.
- **다시 허용하려면** 소스의 CSP 별 SECRET_KEY 정의(`secretKeySpecs`, [src/service/secret_key_credential.go](https://github.com/m-cmp/mc-iam-manager/blob/main/src/service/secret_key_credential.go))에서 aws 행의 `saveBlocked` 를 빈 값으로 바꿔 빌드합니다. 설정이나 환경변수로는 바꿀 수 없습니다.

## 관련 문서

- [CSP Integration — SECRET_KEY](CSP-Integration#secret_key)
- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)
