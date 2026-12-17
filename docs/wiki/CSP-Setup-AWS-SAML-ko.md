# AWS SAML 설정 절차 (서비스 계정 방식, 요약)

AWS SAML 을 **서비스 계정 방식**으로 구성하는 순서를 CSP 쪽·Keycloak 쪽·mc-iam-manager 쪽으로 나눠 요약합니다. 이 방식은 플랫폼 관리자 비밀번호를 쓰지 않고, OIDC IdP Config 없이 SAML 만으로 관리와 발급을 합니다. 상세는 [AWS SAML 구성 절차 10절](CSP-AWS-SAML-Guide-ko#10-서비스-계정-방식-saml-만-쓰는-계정)에 있습니다.

## 개요

| 용도 | Keycloak 교환 클라이언트(서비스 계정) | SAML 클라이언트 | IdP Config 키 |
|---|---|---|---|
| 관리(Role 생성·삭제, 정책 연결, 신뢰 정책) | `mciam-saml-mgmt` | `https://signin.aws.amazon.com/saml` | `management_saml_client_id` |
| 사용자 임시자격증명 | `mciam-saml-issue` | `urn:amazon:webservices` | `saml_client_id` |

- STS 세션 이름은 `service-account-mciam-saml-issue` 입니다(관리 작업은 `service-account-mciam-saml-mgmt`).
- 사용자용 Role 은 mc-iam-manager 가 AWS 에 만듭니다.

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<ACCOUNT_ID>` | AWS 계정 ID |
| `<SAML_PROVIDER>` | AWS SAML Provider 이름 |
| `<MGMT_ROLE>` | 관리용 Role 이름 |
| `<TARGET_ROLE>` | 사용자용 Role 이름 (`mciam-` 접두사) |

## 1. CSP 쪽 (AWS)

1. **SAML Provider:** `<ISSUER>/protocol/saml/descriptor` 를 받아 등록합니다.

   ```bash
   curl -s "<ISSUER>/protocol/saml/descriptor" > kc-descriptor.xml
   aws iam create-saml-provider --name <SAML_PROVIDER> --saml-metadata-document file://kc-descriptor.xml
   ```

   metadata 에는 Keycloak realm 서명 인증서가 들어 있습니다. 키를 바꾸거나 Keycloak 을 다시 설치하면 `update-saml-provider` 로 다시 올립니다.
2. **관리용 Role `<MGMT_ROLE>`:** 신뢰 정책

   ```json
   { "Effect": "Allow",
     "Principal": { "Federated": "arn:aws:iam::<ACCOUNT_ID>:saml-provider/<SAML_PROVIDER>" },
     "Action": "sts:AssumeRoleWithSAML",
     "Condition": { "StringEquals": { "SAML:aud": "https://signin.aws.amazon.com/saml" } } }
   ```

   권한은 mc-iam-manager 가 관리할 Role·정책(`role/mciam-*`, `policy/mciam-*`)에 필요한 것과 `iam:GetSAMLProvider` 만 줍니다. 다른 Role 을 바꿀 수 있는 권한이나 `iam:PassRole` 은 주지 않습니다.
3. **사용자용 Role:** mc-iam-manager 가 만듭니다(3-4).

## 2. Keycloak 쪽

| 무엇 | 누가 |
|---|---|
| 교환 클라이언트 2개, SAML 클라이언트 2개, 교환 policy, 관리용 Role 쌍 | **설정 API** `POST /api/setup/keycloak-saml` (없는 것만 만들고, 기존 설정과 다르면 `needs_attention` 으로 알림) |
| 사용자용 Role 쌍(`RoleARN,ProviderARN`) | mc-iam-manager 가 역할 매핑 때 추가 |
| 기존 policy 가 다른 permission 과 공유될 때의 정리 | 수동 ([AWS SAML 구성 절차 10-3](CSP-AWS-SAML-Guide-ko#10-3-사용자용-교환-policy-경우-ab)) |

- 전제: Keycloak 기동 옵션 `KC_FEATURES: token-exchange,admin-fine-grained-authz`
- SAML 클라이언트 ID `urn:amazon:webservices` 는 AWS 가 요구하는 Audience 이므로 바꾸지 않습니다.

## 3. mc-iam-manager 쪽

1. CSP Account: `csp_type: 'aws'`, `account_info: { account_id, region }`
2. SAML IdP Config (`auth_method: 'SAML'`)

   | `config` 키 | 값 |
   |---|---|
   | `role_arn` | 관리용 Role ARN |
   | `saml_provider_arn` | SAML Provider ARN |
   | `management_saml_client_id` | `https://signin.aws.amazon.com/saml` |
   | `saml_client_id` | `urn:amazon:webservices` |

3. 설정 API (플랫폼 관리자): `POST /api/setup/keycloak-saml` `{ "cspIdpConfigId": <ID> }` → `result` 가 `completed` 인지 확인. `needs_attention` 이면 `items[].guidance` 대로 고친 뒤 다시 실행합니다.
4. CSP Role: `POST /api/roles/csp` `{ cspRoleName: '<TARGET_ROLE>', cspType: 'aws', authMethod: 'SAML', cspIdpConfigId, extendedConfig: { saml_client_id: 'urn:amazon:webservices' } }` → AWS 에 Role 과 SAML 신뢰 정책을 만듭니다.
5. 역할 매핑 `POST /api/roles/csp-roles` `{ roleId, cspType: 'aws', cspRoleId, authMethod: 'SAML' }` → 응답 `samlPair` 가 applied 인지 확인. 사용자 할당.
6. **30초쯤 기다린 뒤** 발급: `POST /api/workspaces/temporary-credentials` `{ workspaceId, cspType: 'aws', authMethod: 'SAML', region }`

## 4. 확인

- `aws sts get-caller-identity` → `assumed-role/<TARGET_ROLE>/service-account-mciam-saml-issue`
- 계정 준비 상태: `GET /api/csp-accounts/id/<CSP_ACCOUNT_ID>/readiness` (④ 연결 테스트가 SAML IdP Config 도 테스트)
- Role 쌍 재동기화(계획만): `POST /api/setup/keycloak-saml/role-pairs/sync`

## 5. 자주 나는 오류

| 증상 | 원인 | 조치 |
|---|---|---|
| 매핑 직후 발급이 `403`/`AccessDenied` | 새 Role·Role 쌍이 AWS IAM 에 반영되기 전 | 30초쯤 뒤 다시 시도 |
| 발급 `400`, Role 쌍 없음·실패 | 사용자용 Role 쌍이 Keycloak 에 없음 | `role-pairs/sync` 를 `{"dryRun": false}` 로 |
| STS `InvalidIdentityToken` | SAML Provider metadata 인증서가 지금 realm 서명 키와 다름 | metadata 다시 올리기(1-1) |
| 설정 API `needs_attention` | 기존 Keycloak 설정이 기대와 다름 | `differences`·`guidance` 대로 수정 후 재실행 |

그 밖의 오류는 [AWS SAML 구성 절차 8절](CSP-AWS-SAML-Guide-ko#8-자주-나는-오류).

## 관련 문서

- [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko)
- [AWS SAML-only Accounts](AWS-SAML-Only-Accounts-ko)
- [AWS OIDC 설정 절차 (요약)](CSP-Setup-AWS-OIDC-ko)
- [CSP Integration](CSP-Integration)
