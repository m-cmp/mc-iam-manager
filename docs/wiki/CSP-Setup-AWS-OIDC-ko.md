# AWS OIDC 설정 절차 (요약)

Keycloak 을 AWS IAM 의 OIDC Provider 로 등록하고, mc-iam-manager 가 STS `AssumeRoleWithWebIdentity` 로 임시자격증명을 발급하게 하는 절차를 CSP 쪽·Keycloak 쪽·mc-iam-manager 쪽으로 나눠 요약합니다. 각 단계의 상세는 [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)에 있습니다.

## 개요

- 사용자용 Role 은 mc-iam-manager 가 AWS 에 직접 만듭니다(이름 `mciam-<이름>`). 그래서 AWS 에는 **관리용 Role** 이 필요합니다.
- STS 세션 이름은 `mciam-<keycloak-user-id>-<unix-time>` 입니다. CloudTrail 에서 사용자를 구분할 수 있습니다.

| 표기 | 뜻 |
|---|---|
| `<ISSUER>` | `https://<KC_DOMAIN>/auth/realms/<REALM>` |
| `<OIDC_CLIENT>` | `MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME` |
| `<ACCOUNT_ID>` | AWS 계정 ID |
| `<ADMIN_ROLE>` | 관리용 Role 이름 |

## 1. CSP 쪽 (AWS)

| 단계 | 값 | 상세 |
|---|---|---|
| OIDC Provider | URL `<ISSUER>`, Audience `<OIDC_CLIENT>` | [기본 절차 2](CSP-Temporary-Credential-Guide-ko#2-aws-해당-환경의-oidc-provider-생성-환경마다-1회--mc-web-console-화면-없음-api-대안-없음) |
| 관리용 Role | Provider 를 신뢰(`<KC_DOMAIN>/auth/realms/<REALM>:aud` = `<OIDC_CLIENT>`), `role/mciam-*`·`policy/mciam-*` 관리 권한 | [기본 절차 3](CSP-Temporary-Credential-Guide-ko#3-aws-관리용-role-준비-환경마다-1회--mc-web-console-화면-없음-api-대안-없음) |
| 사용자용 Role | mc-iam-manager 가 만듦(3절) | |

- **thumbprint:** AWS 는 신뢰하는 CA 목록으로 issuer 인증서를 확인하므로 콘솔이 채우는 값을 그대로 둡니다. 직접 넣는다면 서버 인증서가 아니라 체인 **마지막 인증서**의 지문을 넣습니다([Alibaba OIDC 2절](CSP-Setup-Alibaba-OIDC-ko#2-지문-구하기)의 명령). 서버 인증서 지문은 인증서 갱신 때 바뀝니다.

## 2. Keycloak 쪽

`<OIDC_CLIENT>` 와 서비스 계정만 있으면 됩니다. 수동 작업이 없습니다([기본 절차 1-1](CSP-Temporary-Credential-Guide-ko#1-1-keycloak-oidc-클라이언트--mc-web-console-화면-없음)).

## 3. mc-iam-manager 쪽

1. CSP Account: `csp_type: 'aws'`, `account_info: { account_id, region }`
2. IdP Config (`auth_method: 'OIDC'`)

   | `config` 키 | 값 |
   |---|---|
   | `role_arn` | 관리용 Role ARN |
   | `oidc_provider_arn` | OIDC Provider ARN |
   | `audience` | `<OIDC_CLIENT>` |

   연결 테스트: `POST /api/csp-idp-configs/id/<IDP_CONFIG_ID>/test`
3. CSP Role: `POST /api/roles/csp` `{ cspRoleName, cspType: 'aws', authMethod: 'OIDC', cspIdpConfigId }` → AWS 에 `mciam-<이름>` Role 과 신뢰 정책을 만듭니다. IDP·IAM Identifier 는 자동으로 채워집니다.
4. 권한 정책 연결: [CSP Policy Management](CSP-Policy-Management-ko)
5. 역할 매핑 `POST /api/roles/csp-roles` `{ roleId, cspType: 'aws', cspRoleId, authMethod: 'OIDC' }`, 사용자 할당
6. 발급: `POST /api/workspaces/temporary-credentials` `{ workspaceId, cspType: 'aws', authMethod: 'OIDC', region }`

## 4. 확인

- `aws sts get-caller-identity` → `assumed-role/mciam-<이름>/mciam-<keycloak-user-id>-<unix-time>`
- 단계별 진단: `POST /api/workspaces/credentials/validate` ([기본 절차 7-3](CSP-Temporary-Credential-Guide-ko#7-3-실패-원인-단계별-진단--화면-없음--api로))
- 계정 준비 상태: `GET /api/csp-accounts/id/<CSP_ACCOUNT_ID>/readiness?checkIssue=true`

## 5. 자주 나는 오류

[기본 절차 7-4](CSP-Temporary-Credential-Guide-ko#7-4-자주-나는-오류)에 정리돼 있습니다. 자주 보는 것:

| 증상 | 조치 |
|---|---|
| `InvalidIdentityToken` / `Not authorized to perform sts:AssumeRoleWithWebIdentity` | Provider Audience 에 `<OIDC_CLIENT>` 가 있는지, 사용자용 Role 신뢰 정책을 점검·재동기화(기본 절차 7-5) |
| `failed to assume role with web identity` (Role 생성·정책 연결) | 관리용 Role 신뢰 관계에 이 환경 issuer 가 없음 (기본 절차 3-3) |
| 새로 만든 Role 로 바로 발급하면 `AccessDenied` | AWS IAM 반영 지연. 몇 초 뒤 다시 시도 |

## 관련 문서

- [AWS SAML 설정 절차 (요약)](CSP-Setup-AWS-SAML-ko)
- [CSP 임시자격증명 설정·발급 절차](CSP-Temporary-Credential-Guide-ko)
- [CSP Integration](CSP-Integration)
