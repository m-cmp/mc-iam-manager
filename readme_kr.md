[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager.svg?type=shield)](https://app.fossa.com/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager?ref=badge_shield)
[![GitHub go.mod Go version](https://img.shields.io/github/go-mod/go-version/m-cmp/mc-iam-manager?label=go.mod)](https://github.com/m-cmp/mc-iam-manager/blob/master/go.mod)
[![GoDoc](https://godoc.org/github.com/m-cmp/mc-iam-manager?status.svg)](https://pkg.go.dev/github.com/m-cmp/mc-iam-manager@master)
[![Release Version](https://img.shields.io/github/v/release/m-cmp/mc-iam-manager)](https://github.com/m-cmp/mc-iam-manager/releases)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://github.com/m-cmp/mc-iam-manager/blob/master/LICENSE)

[M-CMP IAM Manager 문서](https://m-cmp.github.io/mc-iam-manager/)

# M-CMP IAM Manager

멀티 클라우드 인프라를 배포하고 관리하기 위한 [M-CMP 플랫폼](https://github.com/m-cmp/docs/tree/main)의 하위 시스템으로 멀티 클라우드 IAM 관리 프레임워크를 제공합니다.

## 목차

- [개요](#개요)
- [주요 기능](#주요-기능)
- [시스템 아키텍처](#시스템-아키텍처)
- [빠른 시작](#빠른-시작)
- [설치 및 설정](#설치-및-설정)
- [메뉴 관리](#메뉴-관리)
- [API 문서](#api-문서)
- [CSP 정책 관리](#csp-정책-관리)
- [임시자격증명과 리전](#임시자격증명과-리전)
- [SAML 만 쓰는 AWS 계정](#saml-만-쓰는-aws-계정)
- [기여하기](#기여하기)
- [라이선스](#라이선스)

## 개요

M-CMP IAM Manager는 멀티 클라우드 환경에서 통합된 권한 부여 및 접근 제어 프레임워크를 제공합니다. 플랫폼 계정/역할 관리, 클라우드 계정/접근 제어 정보 통합 관리, 그리고 워크스페이스 관리 기능을 통해 기존 멀티 클라우드 서비스에 대한 보안 정책 결정, 수립 및 시행을 지원합니다.

### 주요 특징

- **멀티 클라우드 지원**: AWS, GCP, Alibaba Cloud, Tencent Cloud, NCP, NHN, KT Cloud, OpenStack 등 다양한 CSP 통합 관리
- **RBAC 기반 접근 제어**: 역할 기반 세분화된 권한 관리
- **중앙화된 관리**: 단일 플랫폼에서 모든 클라우드 리소스 접근 제어
- **임시 자격 증명**: JWT 기반 안전한 임시 접근 권한 발급

## 주요 기능

### 🏢 **엔터프라이즈 멀티 클라우드 환경 관리**
- **다중 CSP 통합 관리**: AWS, GCP, Alibaba Cloud, Tencent Cloud, NCP, NHN, KT Cloud, OpenStack 등 여러 클라우드 서비스 제공업체의 IAM을 통합 관리
- **중앙화된 권한 제어**: 모든 클라우드 리소스에 대한 접근 권한을 단일 플랫폼에서 관리
- **RBAC (역할 기반 접근 제어)**: 사용자 역할에 따른 세분화된 권한 관리
- **임시 자격 증명**: JWT 기반의 안전한 임시 접근 권한 발급

## 시스템 아키텍처

```
Internet
    |
    v
[Nginx Reverse Proxy] (Port 80/443)
    |
    +---> [IAM Manager] (Port 5000)
    |
    +---> [Keycloak] (Port 8080)
    |
    +---> [PostgreSQL] (Port 5432)
```

### 구성 요소

- **Nginx**: 리버스 프록시, SSL 종료, 정적 파일 서빙
- **IAM Manager**: 메인 애플리케이션 (Echo Framework)
- **Keycloak**: 인증 및 권한 관리
- **PostgreSQL**: 데이터베이스
- **Certbot**: SSL 인증서 발급(prod 모드), cron으로 하루 2회 자동 갱신(`scripts/renew-cert.sh`)

## 빠른 시작

[mc-admin-cli](https://github.com/m-cmp/mc-admin-cli/blob/main/README.md) 안에 mc-iam-manager가 포함되어 있습니다.

### 필수 조건

- **운영체제**: Ubuntu 22.04 (테스트 완료)
- **네트워크**: 외부 접근 가능 (HTTPS-443, HTTP-80, SSH-ANY)
- **Docker**: Docker 24+ 및 Docker Compose v2
- **데이터베이스**: PostgreSQL
- **도메인**: SSL 인증서 발급을 위한 도메인 (프로덕션 환경)
- **이메일**: SSL 인증서 발급용 이메일 주소

### 설치 단계

#### 1단계: 소스 복사

```bash
git clone https://github.com/m-cmp/mc-iam-manager <YourFolderName>
cd <YourFolderName>
```

#### 2단계: 환경 설정

```bash
# 환경 설정 파일 복사
cp .env_sample .env

# 환경 변수 편집
nano .env
```

**주요 설정 항목:**
- `MC_IAM_MANAGER_EXTERNAL_DOMAIN`: 도메인 이름 (예: mciam.m-cmp.org)
- `MC_IAM_MANAGER_CERT_EMAIL`: SSL 인증서 발급용 이메일
- `MC_IAM_MANAGER_PORT`: 애플리케이션 포트 (기본값: 5000)
- `MC_IAM_MANAGER_KEYCLOAK_ADMIN`: Keycloak 관리자 계정
- `MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD`: Keycloak 관리자 비밀번호

#### 3단계: 인증서 설정

**개발 환경 (자체 인증서):**
- [자체 인증서 발급 가이드](https://github.com/m-cmp/mc-iam-manager/wiki/%EC%9E%90%EC%B2%B4-%EC%9D%B8%EC%A6%9D%EC%84%9C-%EB%B0%9C%EA%B8%89)

**프로덕션 환경 (CA 인증서):**
- [CA 인증서 발급 가이드](https://github.com/m-cmp/mc-iam-manager/wiki/CA-%EC%9D%B8%EC%A6%9D%EC%84%9C-%EB%B0%9C%EA%B8%89)

#### 4단계: 시스템 배포

**전체 시스템 배포 (권장):**
```bash
sudo docker compose -f docker-compose.yaml up -d
```

**SSL 인증서 포함 배포 (프로덕션):**
```bash
sudo docker compose -f docker-compose.yaml -f docker-compose.cert.yaml up -d
```

**소스 코드 직접 실행:**
```bash
cd ./src
go run main.go
```

### Docker 로컬 빌드 배포

`mc-iam-manager` 서비스는 로컬의 `Dockerfile.mciammanager`를 사용하여 컨테이너 이미지를 빌드하도록 구성되어 있습니다.

#### 빌드 설정

`docker-compose.yaml`에서 다음과 같이 설정되어 있습니다:

```yaml
mc-iam-manager:
  build:
    context: .
    dockerfile: Dockerfile.mciammanager
  image: cloudbaristaorg/mc-iam-manager:edge
```

#### 배포 방법

**1. mc-iam-manager 빌드 및 실행:**
```bash
# 로컬 Dockerfile로 빌드하고 시작
docker-compose up --build mc-iam-manager

# 백그라운드로 실행
docker-compose up --build -d mc-iam-manager
```

**2. 전체 서비스 실행:**
```bash
# 모든 서비스 빌드 및 시작
docker-compose up --build -d
```

**3. 완전 재빌드:**
```bash
# 캐시 없이 강제 재빌드
docker-compose build --no-cache mc-iam-manager
docker-compose up -d mc-iam-manager
```

**4. 의존성 서비스와 함께 실행:**
```bash
# 필수 서비스와 함께 mc-iam-manager 시작
docker-compose up -d mc-iam-manager-db mc-iam-manager-kc mc-iam-manager
```

#### 서비스 의존성

`mc-iam-manager` 서비스는 다음 서비스가 필요합니다:
- `mc-iam-manager-db` (PostgreSQL 데이터베이스)
- `mc-iam-manager-kc` (인증을 위한 Keycloak)

`mc-iam-manager`를 실행하면 의존성 서비스가 자동으로 시작됩니다.

#### 이미지 관리

```bash
# 최신 이미지 가져오기 (사전 빌드된 이미지 사용 시)
docker-compose pull

# Docker 이미지 목록 확인
docker images | grep mc-iam-manager

# 이전 이미지 제거
docker rmi cloudbaristaorg/mc-iam-manager:edge
```

#### 5단계: 가동 확인

```bash
curl https://<your domain or localhost>:<port>/readyz
```

## 설치 및 설정

### 초기 설정

#### 1. 인증 관련 설정

**프로덕션 환경 (도메인 및 CA 인증서):**
```bash
./asset/setup/0_preset_prod.sh
```

**개발 환경 (localhost 및 자체 인증서):**
```bash
./asset/setup/0_preset_dev.sh
```

#### 2. 기본 설정

**자동 설정 (권장):**
```bash
./asset/setup/1_setup_auto.sh
```

**수동 설정:**
```bash
./asset/setup/1_setup_manual.sh
```

### 설정 단계

1. **플랫폼 및 관리자 초기화**
   - Keycloak Realm 생성
   - Keycloak Client 생성
   - 기본 역할 생성 및 등록
   - 기본 워크스페이스 생성
   - 메뉴(`menu.yaml`) 및 역할-메뉴 시드(`permission.yaml`) 로드 — [메뉴 관리](#메뉴-관리) 참고
   - 플랫폼 관리자 사용자 생성

2. **API 리소스 설정**
   - API 리소스 데이터 초기화
   - 클라우드 리소스 데이터 설정
   - API-클라우드 리소스 매핑

3. **CSP 역할 설정**
   - CSP 역할 초기화
   - 마스터 역할-CSP 역할 매핑
   - CSP 역할에 CSP 정책 연결 — [CSP 정책 관리](#csp-정책-관리) 참고

### CSP IDP 설정 (프로덕션 환경)

1. **CSP 콘솔 설정**
   - IAM 메뉴에 IDP 설정 추가
   - IAM 역할 추가 (prefix: `mciam-`). IAM Manager 는 `mciam-<role>` 을 만들고 매핑한다. 이름이 `mciam_*` 인 역할은 IAM Manager 가 관리하지 않는다
   - 역할 권한 설정
   - Trust Relation 설정

2. **MC-IAM-Manager 설정**
   - CSP 역할 추가
   - 역할 매핑 설정


## 메뉴 관리

플랫폼 콘솔 메뉴 시드 및 런타임 역할-메뉴 매핑.

### 시드 파일 (`asset/menu/`)

- `menu.yaml` — 메뉴 트리 (id, parent, path, menu resource). 이 파일은 **폴백 / 다운로드 캐시**이지 진실 소스가 아니다 — 플랫폼 전체의 canonical 메뉴 카탈로그는 mc-web-console의 `conf/webconsole_menu_resources.yaml`이다. mc-admin-cli 배포에서는 그 파일의 사본이 이 컨테이너에 마운트되고 `MC_WEB_CONSOLE_MENUYAML`이 그 마운트 경로를 가리킨다. env가 URL이면 `initial-menus`가 다운로드해 이 로컬 사본을 덮어쓴다.
- `permission.yaml` — 역할 중심 시드: `permissions → role → menus | operations | csps` (`operations` / `csps`는 예약). 참조하는 메뉴 id는 DB에 존재해야 하며, 없는 id는 건너뛰고 `missingPermissionMenuIDs`로 보고한다.
- `MC_WEB_CONSOLE_MENU_PERMISSIONS` — permission 시드의 경로 또는 YAML URL (샘플 기본값: `asset/menu/permission.yaml`). 확장자는 `.yaml` / `.yml`이어야 함. 구 CSV URL은 더 이상 시드 소스가 아님.
- `MC_WEB_CONSOLE_MENUYAML` (선택) — 메뉴 트리 YAML: 로컬 경로(작업 디렉토리 기준, 그대로 읽음) 또는 원격 URL

### 최초 1회 시딩, 이후에는 DB 편집

메뉴와 역할-메뉴 매핑은 **최초 설치 시 1회만** yaml에서 시딩한다. 그 뒤로는 DB가 진실이며, 메뉴는 `/api/menus`(또는 콘솔 Menus 화면), 매핑은 `/api/menus/platform-roles`로 변경한다. 시드를 다시 실행해도 이 편집은 덮어써지지 않는다:

- `POST /api/setup/initial-menus` — `MC_WEB_CONSOLE_MENUYAML`(또는 로컬 `filePath`)에서 시딩. DB에 이미 (`home` 외) 메뉴가 있으면 **skip**하고 `200 {skipped: true, existingMenuCount}`를 돌려주므로 설치 스크립트 재실행이 멱등이다. `?force=true`를 주면 yaml로 덮어쓰되, 그 전에 현재 역할-메뉴 매핑을 `asset/menu/backups/`에 저장한다(응답 `backupPath`). 권한 시드로 체이닝되며 응답에 `permissionsWarning`, `orphanMenusDetected`(yaml에 없는 DB id — 삭제하지 않음), `missingPermissionMenuIDs`도 실린다.
- `POST /api/setup/initial-menus2` — 같은 가드/force 동작이지만 메뉴 YAML을 요청 바디로 직접 받음(다운로드 없음, 권한 체이닝 없음) — 아직 병합되지 않은 로컬 변경을 먼저 시험해볼 때 유용
- `GET /api/setup/initial-role-menu-permission-yaml` — `permission.yaml`에서 매핑 시드 (`POST /api/initial-admin` 내부에서도 실행). **additive**: 기존 매핑은 유지되지만, 런타임에 삭제한 매핑이 yaml에 남아 있으면 되살아난다. `missingPermissionMenuIDs` 보고.
- `GET /api/setup/initial-role-menu-permission` — **삭제됨**; 이 CSV 라우트는 더 이상 존재하지 않음. `initial-role-menu-permission-yaml` 사용
- 설정 스크립트 (`conf/mc-iam-manager/1_setup_auto.sh`): 메뉴 등록 후 Step 4-1에서 `filePath` 없이 YAML 시드 호출 (서버가 env / 로컬 asset 해석)

### 런타임 변경 시 안전장치

- 역할-메뉴 매핑 변경 전: `GET /api/setup/backup-role-permissions?save=true`
- 복원: `POST /api/setup/restore-role-permissions?mode=additive|replace-role`
- 상세: [`docs/ROLE-PERMISSION-BACKUP-USAGE.md`](docs/ROLE-PERMISSION-BACKUP-USAGE.md)
- 일상 변경: 개별 매핑은 `POST` / `DELETE` `/api/menus/platform-roles`

구분: `permission.yaml`은 시드용 목표 템플릿이고, `role-permission-backup`은 실제 DB 스냅샷입니다.

### 데모 RBAC (선택, 온보딩에 포함되지 않음)

`scripts/demo/setup-demo-rbac.sh`는 역할 슬롯 15개(5모듈×3단계: viewer/operator/admin)를 준비한다 — 그중 13개는 순수 신규이고, 2개(`billviewer`/`billadmin`)는 아래([역할 관리](#역할-관리)) 기본 역할과 겹쳐 중복 생성하지 않고 재사용한다. `asset/menu/backups/role-permission-backup-demo-rbac.yaml`의 메뉴 매핑을 `POST /api/setup/restore-role-permissions?mode=additive`로 적용한다. 완전히 별도의 수동·멱등 스크립트이며 어떤 설치 스크립트도 자동으로 호출하지 않는다. 사용법은 스크립트 상단 주석 참고.

## 운영 관리

### 로그 확인

```bash
# 특정 서비스 로그 확인
sudo docker compose logs [service-name]

# 실시간 로그 모니터링
sudo docker compose logs -f [service-name]
```

### 백업

```bash
# PostgreSQL 데이터 백업
sudo docker exec <mc-iam-manager-db 서비스명> pg_dump -U <db사용자> <db명> > backup.sql

# Keycloak 데이터 백업
sudo tar -czf keycloak-backup.tar.gz container-volume/keycloak/
```

### 업데이트

```bash
# 이미지 업데이트
sudo docker compose -f docker-compose.yaml pull
sudo docker compose -f docker-compose.yaml up -d
```

## API 문서

### Swagger 문서 생성

```bash
cd ./src
swag init --output ./docs
```

### API 문서 접근

- **온라인 문서**: https://m-cmp.github.io/mc-iam-manager/
- **로컬 문서**: `http://localhost:<port>/swagger/index.html` (로그인 없이 열람, `MC_IAM_MANAGER_SWAGGER_ENABLED=false`로 끌 수 있음)

## 사용자 관리

### 기본 사용자 추가

1. **플랫폼 관리자 로그인**
   ```bash
   POST /api/auth/login
   {
     "id": "<MC_IAM_MANAGER_PLATFORMADMIN_ID>",
     "password": "<MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD>"
   }
   ```

2. **사용자 추가**
   - 사용자 계정 생성
   - 사용자-역할 매핑
   - 워크스페이스 공유 (선택사항)

### 역할 관리

**기본 역할:**
- `admin`: 관리자 권한
- `operator`: 운영자 권한
- `viewer`: 조회 권한
- `billadmin`: 비용 관리 권한
- `billviewer`: 비용 조회 권한

## CSP 정책 관리

CSP 정책(AWS IAM 정책)은 IAM Manager 에 등록하고 CSP 역할에 연결한다. IAM Manager 는 관리용 Role 로 변경을 AWS 에 반영한 뒤 DB 에 기록한다. 모든 경로는 `/api/csp-policies` 아래에 있다. 조회는 플랫폼 역할이 필요하고, 생성·수정·삭제·sync·연결·해제는 플랫폼 관리자가 필요하다.

### 정책 타입

| `policy_type` | 의미 | 생성 입력 | 가능한 동작 |
|---|---|---|---|
| `inline` | CSP 역할 **1개** 전용 사본 | `name`, `policy_doc` | 생성, 문서 수정, 역할 1개에 연결·해제 |
| `managed` | AWS 관리형 정책(`arn:aws:iam::aws:policy/...`) | `name`, `policy_arn` | 등록, 연결·해제. **문서 수정 불가** |
| `custom` | 고객 관리형 정책, 여러 역할이 공유 | (A) `name` + `policy_doc`: IAM Manager 가 AWS 에 `mciam-<name>` 생성(`name` 이 `mciam-` 로 시작하지 않을 때만 접두사를 붙임)<br>(B) `name` + `policy_arn`: 기존 정책 등록 | 생성·문서 수정·삭제는 `mciam-*` 만, 연결·해제는 모두 |

- inline 정책은 CSP 역할 1개에만 연결된다. 두 번째 역할에 연결하면 `400`("An inline policy can be attached to only one CSP Role…")이다. 여러 역할이 같은 권한을 쓰려면 `custom` 정책을 쓴다.
- `managed` 는 AWS 관리형 ARN 만 받는다. AWS 에 없는 ARN 도 등록은 되지만, 연결할 때 AWS 에서 실패한다([AWS 반영 실패도 200](#aws-반영-실패도-200) 참고).

### 범위와 거부 규칙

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
  - AWS 는 [SAML 만 쓰는 AWS 계정](#saml-만-쓰는-aws-계정)의 규칙으로 고른 관리용 IdP Config 로 호출한다. `role_arn` 이 있는 활성 OIDC Config 1개, 그런 OIDC Config 가 없으면 관리용 값이 모두 있는 활성 SAML Config 1개다. 그 밖은 `400 invalid_request` 이고 메시지에 고칠 내용을 안내한다. SECRET_KEY Config 는 쓰지 않는다.

### API 목록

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

### 오류 코드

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

### AWS 반영 실패도 200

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

### 관리용 Role 권한

IAM Manager 는 관리용 Role(`mciam-admin`)로 AWS 를 호출한다. CSP 역할 설정에 쓰는 권한 외에 다음이 필요하다.

- `arn:aws:iam::<account-id>:role/mciam-*` 에 연결·해제: `iam:AttachRolePolicy`, `iam:DetachRolePolicy`, `iam:PutRolePolicy`, `iam:DeleteRolePolicy`
- `arn:aws:iam::<account-id>:policy/mciam-*` 에 정책 정의: 생성, 버전 생성·조회·삭제, 조회, 삭제(`iam:CreatePolicy`, `iam:CreatePolicyVersion`, `iam:ListPolicyVersions`, `iam:DeletePolicyVersion`, `iam:GetPolicy`, `iam:GetPolicyVersion`, `iam:DeletePolicy`)
- `*` 에 `iam:ListPolicies`(sync)
- `arn:aws:iam::aws:policy/*` 에 AWS 관리형 정책 문서 조회: `iam:GetPolicy`, `iam:GetPolicyVersion`

권한이 없으면 위 방식대로 실패한다(`200` + `failed`, 또는 `502 csp_error`). AWS 문서 조회도 `502 csp_error` 다.

### 기존 데이터

위 정책 타입이 정해지기 전에 만든 행은 자동으로 옮기지 않는다. 릴리스 노트의 마이그레이션 SQL 을 쓴다.

## 임시자격증명과 리전

`POST /api/workspaces/temporary-credentials`(발급)와 `POST /api/workspaces/credentials/validate`(진단)는 `region` 을 선택으로 받는다. IAM Manager 는 다음 순서로 리전을 정한다.

1. 요청의 `region` (`regionSource: "request"`)
2. 대상 CSP Role 이 속한 CSP 계정의 `account_info.region` (`regionSource: "account"`)
3. CSP 기본 리전(서울) (`regionSource: "default"`). `warnings` 에 계정 리전 미설정을 알린다.

| CSP | 기본 리전 |
|---|---|
| aws | `ap-northeast-2` |
| tencent | `ap-seoul` |
| alibaba | `ap-northeast-2` (응답에만 쓴다. Alibaba STS 는 엔드포인트가 하나다) |
| gcp, 그 밖 | 없음: 리전 없이 진행한다 (`regionSource: "none"`) |

- 응답에는 `region`(실제로 쓴 값), `regionSource`, `warnings` 가 들어간다.
- `region` 형식이 잘못되면 `400 invalid_region` 이다(통과 예: `ap-northeast-2`, `ap-seoul`, `cn-hangzhou`, `asia-northeast3`).
- 실행 중에는 환경변수 `AWS_REGION` 을 읽지 **않는다**. readiness 점검, IdP Config 연결 테스트, CSP 계정 검증도 같은 순서를 쓴다.

### 엔드포인트

- AWS: SDK 가 정한 리전의 리전 STS 엔드포인트 `https://sts.{region}.amazonaws.com` 을 호출한다.
- Tencent: `https://sts.tencentcloudapi.com` 에 리전을 `X-TC-Region` 헤더로 보낸다. Alibaba: `https://sts.aliyuncs.com`.
- 엔드포인트 설정은 남아 있지만 **어느 것도 실제 호출 주소를 바꾸지 않는다**: `.env` 의 `TEMPORARY_SECURITY_CREDENTIALS_ENDPOINT_AWS`, mc-admin-cli `.env` 의 `MC_IAM_MANAGER_AWS_STS_ENDPOINT`, IdP Config 의 `sts_endpoint`, `AWS_STS_ENDPOINT`(서버가 쓰지 않는 `src/csp/aws` 패키지만 읽음).

### CSP 계정 리전

- 기본 리전은 CSP 계정의 `account_info.region` 에 둔다(`POST /api/csp-accounts`, `PUT /api/csp-accounts/id/{id}`, 또는 Cloud SP 화면). 모든 CSP 에서 선택이고, 값이 있으면 형식을 검사한다.
  - 수정: `account_info` 에 `region` 키가 없으면 기존 리전을 그대로 둔다. `"region": ""` 은 삭제다. `account_info` 의 다른 키는 지금처럼 통째로 바뀐다.
- AWS 기본 CSP 계정(`aws-default`)의 최초 값은 mc-admin-cli `.env` 의 `MC_IAM_MANAGER_AWS_DEFAULT_REGION`(기본 `ap-northeast-2`)이다. 최초 설정에서 계정을 만들 때만 쓴다.

```sql
-- 리전이 없는 CSP 계정 (기본 리전을 쓴다)
SELECT id, name, csp_type, account_info FROM mcmp_csp_accounts
 WHERE coalesce(account_info->>'region', '') = '';
```

## SAML 만 쓰는 AWS 계정

OIDC IdP Config 없이 SAML IdP Config 만으로 AWS 계정을 관리하고 쓸 수 있다. 이때 IAM Manager 는 플랫폼 관리자 비밀번호 대신 Keycloak 서비스 계정 2개를 쓴다.

| 용도 | 교환 클라이언트(서비스 계정) | SAML 클라이언트 | IdP Config 키 |
|---|---|---|---|
| 관리(Role 생성, 정책 연결, 신뢰 정책, 정책 동기화) | `mciam-saml-mgmt` | `https://signin.aws.amazon.com/saml` | `management_saml_client_id` |
| 사용자 임시자격증명 | `mciam-saml-issue` | `urn:amazon:webservices` | `saml_client_id` |

두 키는 서로 대신하지 않고, 같은 클라이언트를 두 용도에 쓸 수 없다. 호출마다 토큰 → SAML assertion 교환 → logout 순서이고, assertion 은 캐시·로그·저장하지 않는다.

### 어떤 IdP Config 를 쓰는가

- 관리에는 활성이고 `role_arn`·`saml_provider_arn`·`management_saml_client_id` 가 모두 있는 SAML Config 만 쓴다. 하나라도 없으면 계정의 활성 OIDC Config 1개로 대신한다. SAML 호출이 실패하면 OIDC 로 바꾸지 않는다.
- CSP Role 하나에 대한 작업은 그 Role 의 IdP Config 를 쓴다. 정책 문서 조회·수정은 그 정책이 연결된 Role 의 IdP Config 를 쓴다. 이것으로 정할 수 없으면 계정 규칙(OIDC 1개, 없으면 관리용 값이 모두 있는 SAML 1개, 그 밖은 `400`)을 쓴다.
- 관련 Role 중 하나라도 IdP Config 가 비활성이거나 다른 계정 소속이면 문서 수정은 `400` 이다.
- 매핑된 CSP Role 을 다른 인증 방식의 IdP Config 로 바꿀 수 없다(`400`). 먼저 매핑을 해제한다.

### 설정 순서

1. AWS 에 Keycloak realm 의 SAML 메타데이터로 SAML identity provider 를 등록하고 관리용 Role 을 만든다. 관리용 Role 은 그 provider 만 신뢰하고(`SAML:aud` = `https://signin.aws.amazon.com/saml`), IAM Manager 가 관리하는 Role·정책에 필요한 권한만 갖는다.
2. SAML IdP Config 를 `role_arn`(관리용 Role), `saml_provider_arn`, `management_saml_client_id` 와 함께 만든다.
3. `POST /api/setup/keycloak-saml` 을 `{"cspIdpConfigId": <id>}` 로 실행한다(플랫폼 관리자). 교환 클라이언트 2개, SAML 클라이언트 2개, 교환 policy, 관리용 Role 쌍 중 없는 것만 만든다. 기존 설정은 바꾸지 않고 다른 점을 `needs_attention` 으로 알려 준다. 고친 뒤 다시 실행한다.
4. `GET /api/csp-accounts/id/{accountId}/readiness` 로 확인한다. ④ 연결 테스트는 관리용 값이 모두 있는 SAML IdP Config 도 테스트한다.
5. 사용자 자격증명을 서비스 계정으로 발급하려면 IdP Config 에 `saml_client_id` 를 넣고(기존 설치는 아래 전환 절차), 대상 CSP Role 을 만들거나 매핑한다.

Keycloak 관리 이벤트의 상세 기록("Include representation")이 켜져 있으면 클라이언트 secret 이 관리 이벤트에 남을 수 있다. 설정 API 는 이를 알려 주지만(`adminEventDetails`) 바꾸지 않는다.

### 사용자 자격증명

- CSP Role 의 IdP Config 에 `saml_client_id` 가 있으면 AWS 임시자격증명을 `mciam-saml-issue` 로 발급한다. 없으면 지금처럼 플랫폼 관리자 password grant 다.
- SAML 클라이언트는 CSP Role 의 `extendedConfig.saml_client_id`, 없으면 IdP Config 의 `saml_client_id` 다. 환경 변수는 쓰지 않는다.
- 대상 Role 마다 Role 쌍(`RoleARN,ProviderARN`)이 사용자용 SAML 클라이언트의 client role 로 있고 `mciam-saml-issue` 서비스 계정에 할당돼야 한다. IAM Manager 가 매핑할 때 추가하고, Role ARN 이나 SAML 클라이언트가 바뀌면 바꾸고, CSP Role 을 지울 때 정리한다. 매핑 해제로는 지우지 않는다.
- 쌍이 없거나 실패 상태면 발급은 `400` 과 다음 조치를 돌려준다. 교환이 실패해도 password grant 로 바꾸지 않는다.
- 매핑(`POST /api/roles/csp-roles`, Master Role 의 `cspRoles`), CSP Role 수정, IdP Config 저장 응답에는 쌍을 다뤘을 때 `samlPair`·`samlPairs` 와 `warnings` 가 붙는다. Keycloak 이 실패해도 저장은 되돌리지 않는다.
- `POST /api/setup/keycloak-saml/role-pairs/sync` 는 매핑과 CSP Role 로 있어야 할 쌍을 계산해 Keycloak 을 맞춘다. `dryRun` 기본값은 `true` 이고, 만들 것·고칠 것·지울 것과 이유를 돌려준다. IAM Manager 가 만들거나 할당한 쌍만 지우고, 관리자가 만든 쌍·하드코드 mapper·관리용 쌍은 남긴다.
- Role 세션 이름이 플랫폼 관리자 사용자 이름에서 `service-account-mciam-saml-issue` 로, SAML NameID 도 서비스 계정 값으로 바뀐다. 이 값으로 찾는 CloudTrail 조회·알림과 `SAML:sub` 같은 신뢰 정책 조건을 고쳐야 한다.

### 사용자용 교환 policy

사용자용 SAML 클라이언트의 token-exchange permission 에는 이 permission 만 쓰는 client policy(logic POSITIVE) 1개가 있고, 그 policy 가 `mciam-saml-issue`(password grant 를 계속 쓸 때는 기존 OIDC 클라이언트도)를 허용해야 한다. 설정 API 가 이를 판정하고, 다르면 policy 를 바꾸지 않고 `guidance` 를 돌려준다.

- **경우 A** — 그 policy 를 이 permission 만 쓴다: policy 의 지금 값 전체를 보내면서 `clients` 에 `mciam-saml-issue` 만 추가한다. 일부 값만 보내면 설명 같은 값이 지워진다.
- **경우 B** — 다른 permission 도 같은 policy 를 쓴다: 거기에 클라이언트를 추가하면 그 permission 의 교환도 열린다. 이 permission 용 client policy 를 새로 만들고, permission 의 policy 목록을 새 policy 하나로 **PUT 한 번에** 바꾼다(permission 전체 값). 새 policy 를 기존 policy 옆에 붙이면 기존 것을 뺄 때까지 새 클라이언트가 거절된다(UNANIMOUS).
- 설정 API 를 다시 실행해 그 항목이 unchanged 인지 확인한다.

### 기존 설치 전환

1. 설정 API 를 실행하고, 사용자용 교환 policy 가 unchanged 가 될 때까지 고친다(경우 A·B).
2. SAML IdP Config 에 `saml_client_id` 를 넣는다. 저장하면 그 Config 에 매핑된 CSP Role 의 쌍을 만들고 `samlPairs` 로 돌려준다. 실패한 항목은 원인을 고친 뒤 `POST /api/setup/keycloak-saml/role-pairs/sync` 를 `{"dryRun": false}` 로 실행한다.
3. 자격증명을 발급하고 CloudTrail 에서 세션 이름을 확인한다.

값을 저장한 뒤 쌍을 만들기까지(같은 요청 안), 또는 Keycloak 이 실패한 뒤 재동기화까지는 그 Role 의 발급이 `400` 일 수 있다. `saml_client_id` 를 지우면 password grant 로 돌아가고 쌍은 남는다.

### 남은 관리용 쌍

설정 API 가 관리용 쌍을 등록하지 못했다거나 이전 쌍이 남아 있다고 알리면, Keycloak 에 쌍이 남아 있을 수 있다. 관리용 SAML 클라이언트의 client role 과 `mciam-saml-mgmt` 서비스 계정의 role 을 확인하고, 필요 없으면 직접 지운다.

### 한계

- Role 쌍 변경의 순서는 IAM Manager 프로세스 하나 안에서만 보장한다. 여러 인스턴스가 같은 CSP Role 을 동시에 바꾸면 그 뒤 재동기화를 실행한다.
- 서비스 계정 하나에 Role 쌍은 100개까지, 쌍 하나는 255자까지다.
- 다른 CSP(GCP, Alibaba, Tencent)의 SAML 은 지금처럼 password grant 다.
- AWS 에서 대상 Role 을 막 만든 직후에는 AWS IAM 반영이 끝날 때까지 몇 초 동안 발급이 `403` 일 수 있다. 잠시 뒤 다시 시도한다.

## 트러블슈팅

### 설치 후 `mc-iam-manager`가 unhealthy 상태로 지속될 때

`docker compose ps`에서 `mc-iam-manager`가 **unhealthy** 이고
`docker logs mc-iam-manager-post-initial` 끝에
`ERROR: 1_setup_auto.sh failed`가 보이면, post-init 컨테이너가
mc-iam-manager의 초기 부팅 완료 전에 실행된 것입니다 (cold-start 타이밍 race).

복구 방법:

```bash
# 1. 모든 사전 조건이 healthy 상태인지 확인
docker compose ps

# 2. 종료된 post-init 컨테이너를 삭제하고 재실행
docker rm mc-iam-manager-post-initial 2>/dev/null
docker compose up -d mc-iam-manager-post-initial
docker logs -f mc-iam-manager-post-initial
# 8단계 각각이 ✓ 로 완료되어야 합니다
# (플랫폼 관리자가 이미 있으면 Step 1 은 건너뜁니다)

# 3. 상태 확인
curl -s http://localhost:${MC_IAM_MANAGER_PORT}/readyz | jq .
# 예상 결과: "status": "healthy"
```

- Step 2 가 HTTP 401 로 실패하면 `MC_IAM_MANAGER_PLATFORMADMIN_ID`·`_PASSWORD` 를 확인합니다. `.env` 를 바꿔도 이미 있는 사용자의 비밀번호는 바뀌지 않습니다.
- 첫 실행이 Step 1 도중에 멈췄다면 Keycloak 기본 역할(realm role)과 기본 회사가 없을 수 있습니다. 다시 실행해도 만들어지지 않습니다.
- 사용 중인 시스템에서 다시 실행하면 Keycloak redirect URI 가 초기화되고(Step 7), 모든 프로젝트가 첫 번째 워크스페이스로 옮겨집니다(Step 8).

> post-init 컨테이너는 멱등(idempotent)하게 설계되어 있어 재실행해도 안전합니다.

### `0_preset_dev.sh` 실행 시 디렉토리 권한 오류

`0_preset_dev.sh`가 `Cannot create ... / is not writable`로 실패하면, 이전 Docker 실행으로 생긴 root 소유 파일이 접근을 막고 있는 것입니다. 아래 명령으로 정리 후 재시도하세요:

```bash
sudo rm -rf container-volume/mc-iam-manager/postgres container-volume/mc-iam-manager/keycloak
./conf/mc-iam-manager/0_preset_dev.sh
```

---

## 기여하기

- **이슈 보고**: [GitHub Issues](https://github.com/m-cmp/mc-iam-manager/issues)
- **토론**: [GitHub Discussions](https://github.com/m-cmp/mc-iam-manager/discussions)
- **아이디어 제안**: [GitHub Issues](https://github.com/m-cmp/mc-iam-manager/issues)

## 라이선스

[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Fm-cmp%2Fmc-iam-manager?ref=badge_large)

이 프로젝트는 Apache 2.0 라이선스 하에 배포됩니다.
