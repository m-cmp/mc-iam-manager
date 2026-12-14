# CSP 정책 관리

계정·IdP Config·CSP Role 은 [CSP Integration](CSP-Integration)을 참고하세요.

CSP 정책(AWS IAM 정책)은 IAM Manager 에 등록하고 CSP 역할에 연결한다. IAM Manager 는 관리용 Role 로 변경을 AWS 에 반영한 뒤 DB 에 기록한다. 모든 경로는 `/api/csp-policies` 아래에 있다. 조회는 플랫폼 역할이 필요하고, 생성·수정·삭제·sync·연결·해제는 플랫폼 관리자가 필요하다.

## 정책 타입

| `policy_type` | 의미 | 생성 입력 | 가능한 동작 |
|---|---|---|---|
| `inline` | CSP 역할 **1개** 전용 사본 | `name`, `policy_doc` | 생성, 문서 수정, 역할 1개에 연결·해제 |
| `managed` | AWS 관리형 정책(`arn:aws:iam::aws:policy/...`) | `name`, `policy_arn` | 등록, 연결·해제. **문서 수정 불가** |
| `custom` | 고객 관리형 정책, 여러 역할이 공유 | (A) `name` + `policy_doc`: IAM Manager 가 AWS 에 `mciam-<name>` 생성(`name` 이 `mciam-` 로 시작하지 않을 때만 접두사를 붙임)<br>(B) `name` + `policy_arn`: 기존 정책 등록 | 생성·문서 수정·삭제는 `mciam-*` 만, 연결·해제는 모두 |

- inline 정책은 CSP 역할 1개에만 연결된다. 두 번째 역할에 연결하면 `400`("An inline policy can be attached to only one CSP Role…")이다. 여러 역할이 같은 권한을 쓰려면 `custom` 정책을 쓴다.
- `managed` 는 AWS 관리형 ARN 만 받는다. AWS 에 없는 ARN 도 등록은 되지만, 연결할 때 AWS 에서 실패한다([AWS 반영 실패도 200](#aws-반영-실패도-200) 참고).

## 범위와 거부 규칙

- IAM Manager 는 IAM 이 관리하는 리소스에만 쓴다.
  - 연결·해제는 이름이 `mciam-*` 인 CSP 역할에만 된다. 다른 역할은 `403 forbidden_policy`. `mciam-*` 밖의 정책도 등록·연결·해제는 된다.
  - `custom` 정책의 AWS 생성·수정·삭제는 `mciam-*` 정책에만 된다. IAM 밖 고객 관리형 정책은 바꾸지 않고, 삭제하면 IAM 기록만 지운다.
  - 관리용 Role 은 대상이 될 수 없다: `409 protected`.
- 거부 정책(`403 forbidden_policy`)
  - AWS 관리형 `AdministratorAccess`, `IAMFullAccess`, `PowerUserAccess`: 등록은 되고, 연결하면 `403` 이다(해제는 된다).
  - `Allow` statement 의 `Action` 이 `*` 또는 `iam:*` 이거나 `NotAction` 을 쓰는 문서: 생성·수정(`inline`, `custom`)과 `inline` 연결 때 거부한다.
- 사용 중인 정책 변경(`409 conflict`)
  - 사용 중은 AWS 에 연결된 상태(`aws_status` 가 `applied`, `detach_failed` 또는 빈 값)를 뜻한다. AWS 반영에 실패한 연결(`failed`)은 변경을 막지 않는다. ARN 이나 이름을 고친 뒤 연결을 다시 요청한다.
  - 사용 중에 `inline` 이름이나 정책 ARN 변경. 먼저 해제한다. (`managed`·`custom` 이름은 아래 이름 변경 규칙을 따른다.)
  - 역할에 연결된 상태(`aws_status` 와 관계없이, `failed` 포함) 또는 IAM 밖 AWS 연결이 남은 상태에서 삭제. `custom` 정책은 IAM 매핑이 없고 AWS `AttachmentCount` 가 0 일 때만 삭제된다.
  - 이미 있는 이름으로 생성
  - 이미 여러 역할에 연결된 inline 정책(기존 데이터)의 문서 수정
- 이름 변경: AWS 에 실제로 있는 이름은 바꿀 수 없다. `managed`(AWS 관리형 ARN)와 ARN 이 있는 `custom` 은 `400` 이다. ARN 이 없는 이전 `custom` 행은 DB 이름만 바뀐다. `inline` 은 사용 중이면 `409 conflict`, 아니면 바꿀 수 있다. `name` 을 보내지 않거나 지금과 같은 이름을 보내면 이름 변경으로 보지 않는다.
- Sync(`POST /api/csp-policies/sync`)는 CSP 계정 1개의 정책을 가져온다. `policy_scope: "Local"`(기본값)은 `mciam-*` 고객 관리형 정책만 `custom` 으로, `AWS` 는 AWS 관리형 정책을 `managed` 로, `All` 은 둘 다 가져온다. 계정 + ARN 으로 기존 행과 맞춘다.
  - AWS 는 [SAML 만 쓰는 AWS 계정](AWS-SAML-Only-Accounts-ko)의 규칙으로 고른 관리용 IdP Config 로 호출한다. `role_arn` 이 있는 활성 OIDC Config 1개, 그런 OIDC Config 가 없으면 관리용 값이 모두 있는 활성 SAML Config 1개다. 그 밖은 `400 invalid_request` 이고 메시지에 고칠 내용을 안내한다. SECRET_KEY Config 는 쓰지 않는다.

## API 목록

요청·응답 필드는 snake_case 다. 연결·해제 응답만 camelCase 다.

| 기능 | 호출 | 요청 | 성공 응답 |
|---|---|---|---|
| 목록 | `POST /api/csp-policies/list` | `{csp_account_id?, policy_type?, name?}` | `CspPolicy[]` |
| 단건 | `GET /api/csp-policies/id/{policyId}` | - | `CspPolicy` |
| 생성 | `POST /api/csp-policies` | `{name, csp_account_id, policy_type, policy_arn?, policy_doc?, description?}` | `201 CspPolicy` |
| 수정 | `PUT /api/csp-policies/id/{policyId}` | `{name?, policy_arn?, policy_doc?, description?}`(바꿀 것만) | `200` `CspPolicy` 필드 + `bindingResults[]` + `warnings[]` |
| 삭제 | `DELETE /api/csp-policies/id/{policyId}` | - | `204` |
| 문서 | `GET /api/csp-policies/id/{policyId}/document` | - | DB 에 저장된 문서. 저장된 문서가 없는 `managed`·`custom` 은 AWS 에서 읽어 DB 문서와 같은 형식의 정책 JSON 으로 돌려준다(`document` 래퍼 없음, DB 에 저장하지 않는다). AWS 에서 읽을 때는 그 정책이 연결된 CSP Role 의 IdP Config 를 쓰고, 이것으로 정할 수 없으면 sync 의 계정 규칙을 쓴다(정할 수 없으면 `400`) |
| 역할의 정책 | `GET /api/csp-policies/role/{roleId}` | - | `CspPolicy` 필드 + `aws_status`(`applied`/`failed`/`detach_failed`/빈 값) + `last_error` + `applied_at` |
| 연결 | `POST /api/csp-policies/attach` | `{csp_role_id, csp_policy_id}`(숫자) | `200 {result: applied\|failed, cspRoleId, cspPolicyId, awsStatus, errorCode?, message, warnings[]}` |
| 해제 | `POST /api/csp-policies/detach` | `{csp_role_id, csp_policy_id}` | `200 {result: detached\|detach_failed, ...}` |
| 가져오기 | `POST /api/csp-policies/sync` | `{csp_account_id, policy_scope: Local\|AWS\|All}` | `CspPolicy[]` |

`csp_account_id` 는 `POST /api/csp-accounts/list` 에서 고른다. `aws_status` 가 빈 값이면 AWS 반영 기능이 생기기 전에 만든 매핑이다. 연결을 다시 요청하면 반영된다.

## 오류 코드

오류는 모두 `{error, errorCode}` 형식이다.

| HTTP | `errorCode` | 경우 |
|---|---|---|
| 400 | `invalid_request` | 필수값 누락·형식 오류, inline 정책의 두 번째 역할 연결, `managed` 문서 수정, `managed`·`custom` 이름 변경 |
| 403 | `forbidden_policy` | `mciam-*` 밖의 역할(연결·해제), `mciam-*` 밖 `custom` 정책의 문서 수정, 거부 정책, `Action: *`·`iam:*`·`NotAction` 문서 |
| 404 | `not_found` | 역할·정책이 없음, 또는 해제 시 역할에 연결돼 있지 않음, 또는 문서 조회 시 AWS 에 정책이 없음 |
| 409 | `conflict` | 사용 중 `inline` 이름·정책 ARN 변경, 역할에 연결된 상태에서 삭제, IAM 밖 AWS 연결이 남은 상태에서 삭제, 같은 이름, 여러 역할에 연결된 inline 문서 수정 |
| 409 | `protected` | 대상이 관리용 Role |
| 500 | `db_error` | DB 갱신 실패(AWS 변경은 되돌림) |
| 502 | `csp_error` | `custom` 정책 생성·수정·삭제, AWS 문서 조회, sync 정책 목록 조회 중 AWS 호출 실패(DB 는 바꾸지 않음) |

## AWS 반영 실패도 200

연결·해제·inline 문서 수정이 AWS 에서 거절돼도 API 는 **200** 을 돌려준다. HTTP 상태가 아니라 본문으로 판정한다.

- 연결·해제: `result` 가 `failed`·`detach_failed`, `errorCode` 가 `csp_error`, `warnings` 에 AWS 오류가 들어 있다. 매핑은 `aws_status`(`failed`·`detach_failed`)와 `last_error` 를 남긴 채 유지된다.
- 수정: `warnings` 와 `bindingResults` 를 본다.
- 역할의 정책: `aws_status` 가 `applied` 가 아닌 행은 AWS 에 반영되지 않은 상태다.

재시도: 원인(ARN, 문서, 관리용 Role 권한 등)을 고친 뒤 같은 연결·해제 요청을 다시 보낸다. IAM Manager 가 매핑을 다시 반영하고 `aws_status` 를 갱신한다. 정책 자체가 잘못됐으면 해제 → 수정 → 다시 연결한다.

예: AWS 에 없는 ARN 의 managed 정책 연결

```bash
curl -s -X POST "https://<iam-manager-host>/api/csp-policies/attach" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"csp_role_id": 12, "csp_policy_id": 34}'
# 200 {"result":"failed","cspRoleId":12,"cspPolicyId":34,"awsStatus":"failed",
#      "errorCode":"csp_error","message":"...","warnings":["... NoSuchEntity ..."]}
```

예: 문서로 `custom` 정책 생성(IAM Manager 가 AWS 에 `mciam-<name>` 을 만든다)

```bash
curl -s -X POST "https://<iam-manager-host>/api/csp-policies" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
        "name": "s3-read",
        "csp_account_id": 1,
        "policy_type": "custom",
        "policy_doc": {
          "Version": "2012-10-17",
          "Statement": [{"Effect": "Allow", "Action": ["s3:ListBucket", "s3:GetObject"], "Resource": "*"}]
        }
      }'
# 201 CspPolicy
```

## 관리용 Role 권한

IAM Manager 는 관리용 Role(`mciam-admin`)로 AWS 를 호출한다. CSP 역할 설정에 쓰는 권한 외에 다음이 필요하다.

- `arn:aws:iam::<account-id>:role/mciam-*` 에 연결·해제: `iam:AttachRolePolicy`, `iam:DetachRolePolicy`, `iam:PutRolePolicy`, `iam:DeleteRolePolicy`
- `arn:aws:iam::<account-id>:policy/mciam-*` 에 정책 정의: 생성, 버전 생성·조회·삭제, 조회, 삭제(`iam:CreatePolicy`, `iam:CreatePolicyVersion`, `iam:ListPolicyVersions`, `iam:DeletePolicyVersion`, `iam:GetPolicy`, `iam:GetPolicyVersion`, `iam:DeletePolicy`)
- `*` 에 `iam:ListPolicies`(sync)
- `arn:aws:iam::aws:policy/*` 에 AWS 관리형 정책 문서 조회: `iam:GetPolicy`, `iam:GetPolicyVersion`

권한이 없으면 위 방식대로 실패한다(`200` + `failed`, 또는 `502 csp_error`). AWS 문서 조회도 `502 csp_error` 다.

## 기존 데이터

위 정책 타입이 정해지기 전에 만든 행은 자동으로 옮기지 않는다. 릴리스 노트의 마이그레이션 SQL 을 쓴다.
