# SAML 만 쓰는 AWS 계정

화면과 API 로 하는 단계별 절차는 [AWS SAML 구성 절차](CSP-AWS-SAML-Guide-ko)를 참고하세요.

OIDC IdP Config 없이 SAML IdP Config 만으로 AWS 계정을 관리하고 쓸 수 있다. 이때 IAM Manager 는 플랫폼 관리자 비밀번호 대신 Keycloak 서비스 계정 2개를 쓴다.

| 용도 | 교환 클라이언트(서비스 계정) | SAML 클라이언트 | IdP Config 키 |
|---|---|---|---|
| 관리(Role 생성, 정책 연결, 신뢰 정책, 정책 동기화) | `mciam-saml-mgmt` | `https://signin.aws.amazon.com/saml` | `management_saml_client_id` |
| 사용자 임시자격증명 | `mciam-saml-issue` | `urn:amazon:webservices` | `saml_client_id` |

두 키는 서로 대신하지 않고, 같은 클라이언트를 두 용도에 쓸 수 없다. 호출마다 토큰 → SAML assertion 교환 → logout 순서이고, assertion 은 캐시·로그·저장하지 않는다.

## 어떤 IdP Config 를 쓰는가

- 관리에는 활성이고 `role_arn`·`saml_provider_arn`·`management_saml_client_id` 가 모두 있는 SAML Config 만 쓴다. 하나라도 없으면 계정의 활성 OIDC Config 1개로 대신한다. SAML 호출이 실패하면 OIDC 로 바꾸지 않는다.
- CSP Role 하나에 대한 작업은 그 Role 의 IdP Config 를 쓴다. 정책 문서 조회·수정은 그 정책이 연결된 Role 의 IdP Config 를 쓴다. 이것으로 정할 수 없으면 계정 규칙(OIDC 1개, 없으면 관리용 값이 모두 있는 SAML 1개, 그 밖은 `400`)을 쓴다.
- 관련 Role 중 하나라도 IdP Config 가 비활성이거나 다른 계정 소속이면 문서 수정은 `400` 이다.
- 매핑된 CSP Role 을 다른 인증 방식의 IdP Config 로 바꿀 수 없다(`400`). 먼저 매핑을 해제한다.

## 설정 순서

1. AWS 에 Keycloak realm 의 SAML 메타데이터로 SAML identity provider 를 등록하고 관리용 Role 을 만든다. 관리용 Role 은 그 provider 만 신뢰하고(`SAML:aud` = `https://signin.aws.amazon.com/saml`), IAM Manager 가 관리하는 Role·정책에 필요한 권한만 갖는다.
2. SAML IdP Config 를 `role_arn`(관리용 Role), `saml_provider_arn`, `management_saml_client_id` 와 함께 만든다.
3. `POST /api/setup/keycloak-saml` 을 `{"cspIdpConfigId": <id>}` 로 실행한다(플랫폼 관리자). 교환 클라이언트 2개, SAML 클라이언트 2개, 교환 policy, 관리용 Role 쌍 중 없는 것만 만든다. 기존 설정은 바꾸지 않고 다른 점을 `needs_attention` 으로 알려 준다. 고친 뒤 다시 실행한다.
4. `GET /api/csp-accounts/id/{accountId}/readiness` 로 확인한다. ④ 연결 테스트는 관리용 값이 모두 있는 SAML IdP Config 도 테스트한다.
5. 사용자 자격증명을 서비스 계정으로 발급하려면 IdP Config 에 `saml_client_id` 를 넣고(기존 설치는 아래 전환 절차), 대상 CSP Role 을 만들거나 매핑한다.

Keycloak 관리 이벤트의 상세 기록("Include representation")이 켜져 있으면 클라이언트 secret 이 관리 이벤트에 남을 수 있다. 설정 API 는 이를 알려 주지만(`adminEventDetails`) 바꾸지 않는다.

## 사용자 자격증명

- CSP Role 의 IdP Config 에 `saml_client_id` 가 있으면 AWS 임시자격증명을 `mciam-saml-issue` 로 발급한다. 없으면 지금처럼 플랫폼 관리자 password grant 다.
- SAML 클라이언트는 CSP Role 의 `extendedConfig.saml_client_id`, 없으면 IdP Config 의 `saml_client_id` 다. 환경 변수는 쓰지 않는다.
- 대상 Role 마다 Role 쌍(`RoleARN,ProviderARN`)이 사용자용 SAML 클라이언트의 client role 로 있고 `mciam-saml-issue` 서비스 계정에 할당돼야 한다. IAM Manager 가 매핑할 때 추가하고, Role ARN 이나 SAML 클라이언트가 바뀌면 바꾸고, CSP Role 을 지울 때 정리한다. 매핑 해제로는 지우지 않는다.
- 쌍이 없거나 실패 상태면 발급은 `400` 과 다음 조치를 돌려준다. 교환이 실패해도 password grant 로 바꾸지 않는다.
- 매핑(`POST /api/roles/csp-roles`, Master Role 의 `cspRoles`), CSP Role 수정, IdP Config 저장 응답에는 쌍을 다뤘을 때 `samlPair`·`samlPairs` 와 `warnings` 가 붙는다. Keycloak 이 실패해도 저장은 되돌리지 않는다.
- `POST /api/setup/keycloak-saml/role-pairs/sync` 는 매핑과 CSP Role 로 있어야 할 쌍을 계산해 Keycloak 을 맞춘다. `dryRun` 기본값은 `true` 이고, 만들 것·고칠 것·지울 것과 이유를 돌려준다. IAM Manager 가 만들거나 할당한 쌍만 지우고, 관리자가 만든 쌍·하드코드 mapper·관리용 쌍은 남긴다.
- Role 세션 이름이 플랫폼 관리자 사용자 이름에서 `service-account-mciam-saml-issue` 로, SAML NameID 도 서비스 계정 값으로 바뀐다. 이 값으로 찾는 CloudTrail 조회·알림과 `SAML:sub` 같은 신뢰 정책 조건을 고쳐야 한다.

## 사용자용 교환 policy

사용자용 SAML 클라이언트의 token-exchange permission 에는 이 permission 만 쓰는 client policy(logic POSITIVE) 1개가 있고, 그 policy 가 `mciam-saml-issue`(password grant 를 계속 쓸 때는 기존 OIDC 클라이언트도)를 허용해야 한다. 설정 API 가 이를 판정하고, 다르면 policy 를 바꾸지 않고 `guidance` 를 돌려준다.

- **경우 A** — 그 policy 를 이 permission 만 쓴다: policy 의 지금 값 전체를 보내면서 `clients` 에 `mciam-saml-issue` 만 추가한다. 일부 값만 보내면 설명 같은 값이 지워진다.
- **경우 B** — 다른 permission 도 같은 policy 를 쓴다: 거기에 클라이언트를 추가하면 그 permission 의 교환도 열린다. 이 permission 용 client policy 를 새로 만들고, permission 의 policy 목록을 새 policy 하나로 **PUT 한 번에** 바꾼다(permission 전체 값). 새 policy 를 기존 policy 옆에 붙이면 기존 것을 뺄 때까지 새 클라이언트가 거절된다(UNANIMOUS).
- 설정 API 를 다시 실행해 그 항목이 unchanged 인지 확인한다.

## 기존 설치 전환

1. 설정 API 를 실행하고, 사용자용 교환 policy 가 unchanged 가 될 때까지 고친다(경우 A·B).
2. SAML IdP Config 에 `saml_client_id` 를 넣는다. 저장하면 그 Config 에 매핑된 CSP Role 의 쌍을 만들고 `samlPairs` 로 돌려준다. 실패한 항목은 원인을 고친 뒤 `POST /api/setup/keycloak-saml/role-pairs/sync` 를 `{"dryRun": false}` 로 실행한다.
3. 자격증명을 발급하고 CloudTrail 에서 세션 이름을 확인한다.

값을 저장한 뒤 쌍을 만들기까지(같은 요청 안), 또는 Keycloak 이 실패한 뒤 재동기화까지는 그 Role 의 발급이 `400` 일 수 있다. `saml_client_id` 를 지우면 password grant 로 돌아가고 쌍은 남는다.

## 남은 관리용 쌍

설정 API 가 관리용 쌍을 등록하지 못했다거나 이전 쌍이 남아 있다고 알리면, Keycloak 에 쌍이 남아 있을 수 있다. 관리용 SAML 클라이언트의 client role 과 `mciam-saml-mgmt` 서비스 계정의 role 을 확인하고, 필요 없으면 직접 지운다.

## 한계

- Role 쌍 변경의 순서는 IAM Manager 프로세스 하나 안에서만 보장한다. 여러 인스턴스가 같은 CSP Role 을 동시에 바꾸면 그 뒤 재동기화를 실행한다.
- 서비스 계정 하나에 Role 쌍은 100개까지, 쌍 하나는 255자까지다.
- 다른 CSP(GCP, Alibaba, Tencent)의 SAML 은 지금처럼 password grant 다.
- AWS 에서 대상 Role 을 막 만든 직후에는 AWS IAM 반영이 끝날 때까지 몇 초 동안 발급이 `403` 일 수 있다. 잠시 뒤 다시 시도한다.
