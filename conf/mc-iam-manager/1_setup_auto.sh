#!/bin/bash

# UID 변수 충돌 방지 - .env 파일이 있으면 source (없으면 env_file 주입값 사용)
source .env 2>/dev/null || true

# ---- 출력 규칙 ----
# 요청 본문, 응답 본문 전체, 비밀번호와 토큰(일부라도)은 출력하지 않는다. 이 스크립트의 출력은 컨테이너 로그에 남는다.

# 표준 입력에서 비밀값으로 보이는 문자열을 가린다.
# 이름이 password·_pass·secret·token 으로 끝나는 변수(대소문자 무관)의 값, "password=..." 같은 쌍, 32자 이상 이어지는 문자열(토큰 등)이 대상이다.
mask_secrets() {
    local text name
    text=$(cat)
    for name in $(compgen -v | grep -iE '(password|_pass|secret|token)$'); do
        [ -n "${!name}" ] && text="${text//"${!name}"/<hidden>}"
    done
    printf '%s\n' "$text" | sed -E \
        -e 's/(([Pp]assword|PASSWORD|[Ss]ecret|SECRET|[Tt]oken|TOKEN|[Aa]uthorization|[Bb]earer)["'"'"']?[[:space:]]*[:=]?[[:space:]]*["'"'"']?)[^[:space:],"'"'"'}]{6,}/\1<hidden>/g' \
        -e 's/[A-Za-z0-9_+=.-]{32,}/<hidden>/g'
}

# print_response <제목> <응답 본문>: JSON 의 message·error·errorCode 만 가려서 보여 준다. 항상 0 을 돌려준다.
print_response() {
    local msg
    msg=$(printf '%s' "$2" | jq -r 'if type == "object" then [.message, .error, .errorCode] | map(select(type == "string" and . != "")) | unique | join(" / ") else "" end' 2>/dev/null | tr '\r\n' '  ' | mask_secrets | cut -c1-300)
    if [ -n "${msg// /}" ]; then
        echo "$1: $msg"
    else
        echo "$1: (response body not shown, ${#2} characters)"
    fi
    return 0
}

# print_auth_response <제목> <응답 본문>: 비밀번호를 보내는 요청(로그인·초기 설정·서비스 등록)용. 서버가 쓰는 고정 문구일 때만 보여 준다. 항상 0 을 돌려준다.
print_auth_response() {
    local msg
    msg=$(printf '%s' "$2" | jq -r 'if type == "object" then ([.message, .error] | map(select(type == "string" and . != "")) | first // "") else "" end' 2>/dev/null)
    case "$msg" in
        "platform admin is already initialized"|"Failed to check existing platform admin"|\
        "Keycloak configuration is not initialized"|"Failed to login as admin"|"Failed to get admin token"|\
        "Failed to setup initial admin"|"Invalid request body"|"Initial admin setup completed successfully"|\
        "Invalid request format"|"Please enter user ID and password"|\
        "Keycloak user information not found (possible account synchronization issue)")
            echo "$1: $msg" ;;
        "Authentication failed:"*)
            echo "$1: Authentication failed" ;;
        *)
            echo "$1: (response body not shown, ${#2} characters)" ;;
    esac
    return 0
}
# ---- 출력 규칙 끝 ----

# 자동화된 설정 함수
auto_setup() {
    echo "=== Starting automated setup process ==="
    
    # 1. 플랫폼 어드민 초기화
    echo "Step 1: Initializing platform admin..."
    init_platform_admin
    if [ $? -ne 0 ]; then
        echo "ERROR: Platform admin initialization failed"
        return 1
    fi
    if [ "$PLATFORM_ADMIN_ALREADY_INITIALIZED" = "true" ]; then
        echo "✓ Platform admin already initialized (skipped)"
    else
        echo "✓ Platform admin initialized successfully"
    fi
    
    # 2. 로그인
    echo "Step 2: Logging in..."
    login
    if [ $? -ne 0 ]; then
        echo "ERROR: Login failed"
        return 1
    fi
    echo "✓ Login successful"
    
    # 2-1. 조직 구조 시드 (organizations.yaml)
    #      조직은 role/menu 와 독립이라 로그인 직후에 만들어 둔다. 이후 조직 편성(팀 등)이
    #      이 트리를 기준점으로 삼는다. 멱등 — 이미 있으면 upsert 된다.
    echo "Step 2-1: Initializing organizations..."
    init_organizations
    if [ $? -ne 0 ]; then
        echo "ERROR: Organization initialization failed"
        return 1
    fi
    echo "✓ Organizations initialized successfully"

    # 3. 역할 데이터 초기화
    echo "Step 3: Initializing predefined roles..."
    init_predefined_roles
    if [ $? -ne 0 ]; then
        echo "ERROR: Role initialization failed"
        return 1
    fi
    echo "✓ Predefined roles initialized successfully"
    
    # 4. 메뉴 데이터 초기화
    echo "Step 4: Initializing menu data..."
    init_menu
    if [ $? -ne 0 ]; then
        echo "ERROR: Menu initialization failed"
        return 1
    fi
    echo "✓ Menu data initialized successfully"

    # 4-1. 역할-메뉴 권한 (YAML) 시드 — init_menu 이후 재시드
    echo "Step 4-1: Initializing role-menu permissions from YAML..."
    init_menu_permissions
    if [ $? -ne 0 ]; then
        echo "ERROR: Role-menu permission (YAML) initialization failed"
        return 1
    fi
    echo "✓ Role-menu permissions initialized successfully"
    
    # 5. API 리소스 데이터 초기화
    echo "Step 5: Initializing API resources..."
    init_api_resources
    if [ $? -ne 0 ]; then
        echo "ERROR: API resources initialization failed"
        return 1
    fi
    echo "✓ API resources initialized successfully"

    # 5-1. 프레임워크 서비스 URL 등록 (sync-projects 전 서비스 레지스트리 선행 등록)
    echo "Step 5-1: Registering framework service URLs..."
    register_framework_services
    if [ $? -ne 0 ]; then
        echo "ERROR: Framework service registration failed"
        return 1
    fi
    echo "✓ Framework services registered successfully"

    # 5-2. Update iframe service URLs to public-accessible addresses
    echo "Step 5-2: Updating iframe service URLs to public addresses..."
    update_public_service_urls
    if [ $? -ne 0 ]; then
        echo "WARNING: Public service URL update failed (non-fatal, iframe may not render remotely)"
    else
        echo "✓ Public service URLs updated successfully"
    fi

    # 6. 프로젝트 동기화
    echo "Step 6: Syncing projects..."
    sync_projects
    if [ $? -ne 0 ]; then
        echo "ERROR: Project sync failed"
        return 1
    fi
    echo "✓ Projects synced successfully"
    
    # 6-1. CSP 임시자격증명용 OIDC 클라이언트 보장 (없으면 생성 + audience mapper)
    echo "Step 6-1: Ensuring Keycloak OIDC client..."
    ensure_oidc_client
    if [ $? -ne 0 ]; then
        echo "WARNING: Keycloak OIDC client ensure failed (non-fatal) — CSP temporary credentials will fail with invalid_client"
    else
        echo "✓ Keycloak OIDC client ensured"
    fi

    # 7. Keycloak client redirect URI 설정
    echo "Step 7: Configuring Keycloak client redirect URIs..."
    configure_keycloak_client_uris
    if [ $? -ne 0 ]; then
        echo "WARNING: Keycloak client redirect URI configuration failed (non-fatal)"
    else
        echo "✓ Keycloak client redirect URIs configured successfully"
    fi

    # 8. 워크스페이스-프로젝트 매핑
    echo "Step 8: Mapping workspace to all projects..."
    map_workspace_projects
    if [ $? -ne 0 ]; then
        echo "ERROR: Workspace-project mapping failed"
        return 1
    fi
    echo "✓ Workspace-project mapping completed successfully"

    # 8-1. platformAdmin에게 기본 workspace의 workspace role 부여
    #      (IAM-BUG-022: platformAdmin이라도 mcmp_user_workspace_roles 매핑이 없으면
    #       ListUserProjectsByWorkspace가 403을 반환하던 문제의 보완 — 핵심 수정은 해당 API의
    #       platformAdmin 우회 분기 추가이며, 이 단계는 클린 설치 직후 실제 매핑이 존재하는
    #       상태를 만들어주는 보완 조치)
    echo "Step 8-1: Assigning platformAdmin a workspace role..."
    assign_platformadmin_workspace_role
    if [ $? -ne 0 ]; then
        echo "WARNING: platformAdmin workspace role assignment failed (non-fatal)"
    else
        echo "✓ platformAdmin workspace role assignment completed successfully"
    fi

    echo "=== Automated setup completed successfully ==="
}

# initial-admin 이 "이미 초기화됨"으로 거절한 응답인지 확인한다.
# 프록시 등 다른 원인의 403 을 성공으로 처리하지 않도록, 서버가 돌려주는 JSON 값과 정확히 비교한다.
is_already_initialized_response() {
    [ "$1" = "403" ] || return 1
    # jq -e 는 입력이 비어 있으면 성공으로 끝날 수 있으므로 종료 코드가 아니라 출력을 비교한다.
    [ "$(printf '%s' "$2" | jq -r 'type == "object" and .error == true and .message == "platform admin is already initialized"' 2>/dev/null)" = "true" ]
}

init_platform_admin() {
    PLATFORM_ADMIN_ALREADY_INITIALIZED=false
    echo "=== Starting Platform Admin Initialization ==="
    echo "Target URL: $MC_IAM_MANAGER_HOST/api/initial-admin"
    echo "Admin Email: $MC_IAM_MANAGER_PLATFORMADMIN_EMAIL"
    echo "Admin Username: $MC_IAM_MANAGER_PLATFORMADMIN_ID"
    
    # 환경 변수 사용
    json_data=$(jq -n \
        --arg email "$MC_IAM_MANAGER_PLATFORMADMIN_EMAIL" \
        --arg password "$MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD" \
        --arg username "$MC_IAM_MANAGER_PLATFORMADMIN_ID" \
        '{email: $email, password: $password, username: $username}')
    
    
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header 'Content-Type: application/json' \
        --data "$json_data" \
        "$MC_IAM_MANAGER_HOST/api/initial-admin")
    
    # HTTP 상태 코드와 응답 본문 분리
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    
    echo "Platform admin init HTTP Status: $http_code"
    print_auth_response "Platform admin init Response Body" "$response_body"
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to make request to platform admin API"
        echo "curl exit code: $?"
        return 1
    fi
    
    # 재실행: 플랫폼 관리자가 이미 있으면 서버가 403 으로 거절한다. 이 경우만 건너뛰고 다음 단계로 진행한다.
    if is_already_initialized_response "$http_code" "$response_body"; then
        PLATFORM_ADMIN_ALREADY_INITIALIZED=true
        echo "ⓘ Platform admin is already initialized — skipping Step 1 and continuing"
        echo "  If the first run stopped partway through Step 1, the predefined Keycloak realm roles and the default company may be missing (later steps do not create them)."
        return 0
    fi

    # HTTP 상태 코드 확인
    if [ "$http_code" != "200" ] && [ "$http_code" != "201" ]; then
        echo "ERROR: Platform admin initialization failed with HTTP status $http_code"
        return 1
    fi
    
    # JSON 응답 검증
    if ! echo "$response_body" | jq . > /dev/null 2>&1; then
        echo "ERROR: Invalid JSON response from platform admin API"
        print_auth_response "Raw response" "$response_body"
        return 1
    fi
    
    # 성공 여부 확인 (응답에 에러가 없는지 확인)
    if echo "$response_body" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: Platform admin initialization failed with error in response"
        echo "Error details:"
        print_auth_response "Error" "$response_body"
        return 1
    fi
    
    echo "✓ Platform admin initialized successfully"
    return 0
}

login() {
    echo "=== Starting Login Process ==="
    echo "Target URL: $MC_IAM_MANAGER_HOST/api/auth/login"
    
    # 환경 변수에서 플랫폼 어드민 정보 사용
    if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ID" ] || [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD" ]; then
        echo "ERROR: Platform admin credentials not found in .env file"
        echo "Please check MC_IAM_MANAGER_PLATFORMADMIN_ID and MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD in .env"
        return 1
    fi
    
    echo "Using platform admin ID: $MC_IAM_MANAGER_PLATFORMADMIN_ID"
    
    # 로그인 요청 JSON 생성
    login_json=$(jq -n \
        --arg id "$MC_IAM_MANAGER_PLATFORMADMIN_ID" \
        --arg password "$MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD" \
        '{id: $id, password: $password}')
    
    
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" --location --header 'Content-Type: application/json' \
        --data "$login_json" \
        "$MC_IAM_MANAGER_HOST/api/auth/login")
    
    # HTTP 상태 코드와 응답 본문 분리
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    
    echo "Login HTTP Status: $http_code"
    print_auth_response "Login Response Body" "$response_body"
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to make login request"
        echo "curl exit code: $?"
        return 1
    fi
    
    # HTTP 상태 코드 확인
    if [ "$http_code" != "200" ]; then
        echo "ERROR: Login failed with HTTP status $http_code"
        if [ "$http_code" = "401" ]; then
            echo "Possible cause: MC_IAM_MANAGER_PLATFORMADMIN_ID/PASSWORD do not match the Keycloak user."
            echo "Setup does not change the password of an existing user, even if .env changes."
            echo "Set the values currently in use, or reset the password in the Keycloak admin console. Also check the Keycloak client settings."
        fi
        return 1
    fi
    
    # 디버깅: jq가 설치되어 있는지 확인
    if ! command -v jq &> /dev/null; then
        echo "ERROR: jq is not installed. Please install jq first."
        return 1
    fi
    
    # 디버깅: 응답이 유효한 JSON인지 확인
    if ! echo "$response_body" | jq . > /dev/null 2>&1; then
        echo "ERROR: Invalid JSON response"
        print_auth_response "Raw response" "$response_body"
        return 1
    fi
    
    # 디버깅: access_token 필드가 있는지 확인
    if ! echo "$response_body" | jq -e '.access_token' > /dev/null 2>&1; then
        echo "ERROR: access_token field not found in response"
        return 1
    fi
    
    MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN="$(echo "$response_body" | jq -r '.access_token')"
    
    # 디버깅: 토큰이 제대로 추출되었는지 확인
    if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ] || [ "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" = "null" ]; then
        echo "ERROR: Failed to extract access token"
        return 1
    fi
    
    echo "✓ Access token extracted successfully"
    echo "✓ Login successful"
    return 0
}

# 조직 구조 시드. asset/organization/organizations.yaml(또는 MC_IAM_MANAGER_ORG 가 가리키는 파일)을
# 읽어 조직 트리를 등록한다. 멱등이라 재실행해도 안전하다.
# init_menu_permissions 와 같은 방식 — 로컬 경로면 filePath 쿼리로 넘기고, URL 이면 서버측 env 해석에 맡긴다.
init_organizations() {
    echo "Initializing organizations from YAML..."

    file_path=""
    yaml_src="${MC_IAM_MANAGER_ORG:-}"
    if [ -n "$yaml_src" ]; then
        case "$yaml_src" in
            http://*|https://*)
                # Rely on server-side MC_IAM_MANAGER_ORG (no filePath query)
                ;;
            *)
                if [ -f "$yaml_src" ]; then
                    file_path="$yaml_src"
                else
                    echo "WARNING: MC_IAM_MANAGER_ORG is set but local file not found: $yaml_src"
                    echo "Falling back to server-side path resolution"
                fi
                ;;
        esac
    fi

    url="$MC_IAM_MANAGER_HOST/api/setup/initial-organizations"
    if [ -n "$file_path" ]; then
        echo "Using local organization YAML filePath=$file_path"
        http_and_body=$(curl -s -w "\n%{http_code}" -X POST -G \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --header 'Content-Type: application/json' \
            --data-urlencode "filePath=$file_path" \
            "$url")
    else
        echo "Calling organization seed without filePath (server resolves MC_IAM_MANAGER_ORG or bundled asset)"
        http_and_body=$(curl -s -w "\n%{http_code}" -X POST \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --header 'Content-Type: application/json' \
            "$url")
    fi

    http_code=$(echo "$http_and_body" | tail -n1)
    body=$(echo "$http_and_body" | sed '$d')
    print_response "Organization seed response ($http_code)" "$body"

    if [ "$http_code" != "200" ]; then
        echo "ERROR: Organization seed failed with HTTP status $http_code"
        return 1
    fi
    return 0
}

init_predefined_roles() {
    echo "Initializing platform roles..."
    IFS=',' read -ra ROLES <<< "$PREDEFINED_ROLE"
    for role in "${ROLES[@]}"; do
        echo "Creating role: $role"
        json_data=$(jq -n --arg name "$role" --arg description "$role Role" \
            '{name: $name, description: $description, roleTypes: ["workspace", "platform"]}')
        response=$(curl -s -X POST \
            --header 'Content-Type: application/json' \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --data "$json_data" \
            "$MC_IAM_MANAGER_HOST/api/roles")
        
        # 응답 검증
        if [ $? -ne 0 ]; then
            echo "ERROR: Failed to create role: $role"
            return 1
        fi
        
        print_response "Response for role $role" "$response"
        
        # 성공 여부 확인
        if echo "$response" | jq -e '.error' > /dev/null 2>&1; then
            echo "ERROR: Failed to create role: $role"
            return 1
        fi
    done
    echo "Platform roles initialized"
    return 0
}

init_menu() {
    echo "Initializing menu data..."
    wget -q -O ./menu.yaml "$MC_WEB_CONSOLE_MENUYAML"
    
    # wget 성공 여부 확인
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to download menu.yaml"
        return 1
    fi
    
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/setup/initial-menus")
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to initialize menu data"
        return 1
    fi
    
    print_response "Menu initialization response" "$response"
    
    # 성공 여부 확인
    if echo "$response" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: Menu initialization failed"
        return 1
    fi
    
    echo "Menu data initialized"
    return 0
}

init_menu_permissions() {
    echo "Initializing role-menu permissions from YAML..."

    # Prefer: query filePath only when a local path is known
    # Default call without filePath (server resolvePermissionSeedPath)
    file_path=""
    yaml_src="${MC_WEB_CONSOLE_MENU_PERMISSIONS:-}"
    if [ -n "$yaml_src" ]; then
        case "$yaml_src" in
            http://*|https://*)
                # Rely on server-side MC_WEB_CONSOLE_MENU_PERMISSIONS (no filePath query)
                ;;
            *)
                if [ -f "$yaml_src" ]; then
                    file_path="$yaml_src"
                else
                    echo "WARNING: MC_WEB_CONSOLE_MENU_PERMISSIONS is set but local file not found: $yaml_src"
                    echo "Falling back to server-side path resolution"
                fi
                ;;
        esac
    elif [ -f "asset/menu/permission.yaml" ]; then
        file_path="asset/menu/permission.yaml"
    elif [ -f "./permission.yaml" ]; then
        file_path="./permission.yaml"
    fi

    url="$MC_IAM_MANAGER_HOST/api/setup/initial-role-menu-permission-yaml"
    if [ -n "$file_path" ]; then
        echo "Using local permission YAML filePath=$file_path"
        http_and_body=$(curl -s -w "\n%{http_code}" -G \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --header 'Content-Type: application/json' \
            --data-urlencode "filePath=$file_path" \
            "$url")
    else
        echo "Calling YAML permission seed without filePath (server resolvePermissionSeedPath)"
        http_and_body=$(curl -s -w "\n%{http_code}" -X GET \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --header 'Content-Type: application/json' \
            "$url")
    fi

    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to call initial-role-menu-permission-yaml"
        return 1
    fi

    http_code=$(printf '%s\n' "$http_and_body" | tail -n1)
    response=$(printf '%s\n' "$http_and_body" | sed '$d')

    print_response "Menu permission (YAML) initialization response (HTTP $http_code)" "$response"

    if [ "$http_code" != "200" ]; then
        echo "ERROR: Menu permission (YAML) initialization failed (HTTP $http_code)"
        return 1
    fi

    if echo "$response" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: Menu permission (YAML) initialization failed"
        return 1
    fi

    echo "Role-menu permissions initialized from YAML"
    return 0
}

init_api_resources() {
    echo "Initializing API resources..."
    if [ -n "$MC_ADMIN_CLI_APIYAML" ]; then
        wget -q -O ./api.yaml "$MC_ADMIN_CLI_APIYAML" && echo "  Downloaded api.yaml from $MC_ADMIN_CLI_APIYAML" || {
            echo "  WARNING: Failed to download api.yaml from $MC_ADMIN_CLI_APIYAML — using local copy"
        }
    else
        echo "  MC_ADMIN_CLI_APIYAML not set — using local api.yaml"
    fi
    if [ ! -f ./api.yaml ]; then
        echo "ERROR: api.yaml not found"
        return 1
    fi
    
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/setup/sync-mcmp-apis")
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to initialize API resources"
        return 1
    fi
    
    print_response "API resources initialization response" "$response"
    
    # 성공 여부 확인
    if echo "$response" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: API resources initialization failed"
        return 1
    fi
    
    echo "API resources initialized"
    return 0
}

register_framework_services() {
    echo "Registering framework service URLs to mcmp_api_services..."

    # api.yaml의 services 섹션에 정의된 서비스들을 POST /api/mcmp-apis 로 등록
    # sync-mcmp-apis는 serviceActions(권한)만 등록하고 service URL 레지스트리는 미처리하므로 별도 등록 필요

    register_service() {
        local name="$1"
        local version="$2"
        local base_url="$3"
        local auth_type="${4:-none}"
        local auth_user="${5:-}"
        local auth_pass="${6:-}"

        json_data=$(jq -n \
            --arg name "$name" \
            --arg version "$version" \
            --arg baseUrl "$base_url" \
            --arg authType "$auth_type" \
            --arg authUser "$auth_user" \
            --arg authPass "$auth_pass" \
            --argjson isActive true \
            '{name: $name, version: $version, baseUrl: $baseUrl, authType: $authType, authUser: $authUser, authPass: $authPass, isActive: $isActive}')

        response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --header 'Content-Type: application/json' \
            --data "$json_data" \
            "$MC_IAM_MANAGER_HOST/api/mcmp-apis")

        http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
        response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')

        if [ "$http_code" = "201" ]; then
            echo "  ✓ Registered: $name ($base_url)"
        elif [ "$http_code" = "409" ]; then
            # 기존 레코드가 있으면 base_url, version, auth 자격증명 모두 업데이트
            PGPASSWORD="$MC_IAM_MANAGER_DATABASE_PASSWORD" psql \
                -h "$MC_IAM_MANAGER_DATABASE_HOST" \
                -p "${MC_IAM_MANAGER_DATABASE_PORT:-5432}" \
                -U "$MC_IAM_MANAGER_DATABASE_USER" \
                -d "$MC_IAM_MANAGER_DATABASE_NAME" \
                -c "UPDATE mcmp_api_services SET base_url='$base_url', version='$version', auth_type='$auth_type', auth_user='$auth_user', auth_pass='$auth_pass', updated_at=NOW() WHERE name='$name';" \
                -q 2>/dev/null \
            && echo "  ✓ Updated: $name ($base_url)" \
            || echo "  ✓ Already registered: $name (psql unavailable, skipped)"
        else
            print_auth_response "  ✗ Failed to register $name (HTTP $http_code)" "$response_body"
            return 1
        fi
        return 0
    }

    # api.yaml의 services 섹션에 정의된 모든 framework 등록
    # mc-iam-manager 자신은 service URL registry 등록 대상에서 제외
    local failed=0
    local current_svc=""
    local current_version=""
    local current_baseurl=""
    local current_auth_type=""

    while IFS= read -r line; do
        # 서비스 이름 감지 (2칸 들여쓰기 + 콜론으로 끝나는 라인)
        if echo "$line" | grep -qE "^  [a-z].*:$"; then
            # 직전 서비스 처리
            if [ -n "$current_svc" ] && [ "$current_svc" != "mc-iam-manager" ]; then
                auth_user=""
                auth_pass=""
                if [ "$current_svc" = "mc-infra-manager" ]; then
                    auth_user="${MC_INFRA_MANAGER_API_USERNAME}"
                    auth_pass="${MC_INFRA_MANAGER_API_PASSWORD}"
                elif [ "$current_svc" = "mc-infra-connector" ]; then
                    auth_user="${MC_INFRA_CONNECTOR_API_USERNAME}"
                    auth_pass="${MC_INFRA_CONNECTOR_API_PASSWORD}"
                fi
                register_service "$current_svc" "$current_version" "$current_baseurl" \
                    "${current_auth_type:-none}" "$auth_user" "$auth_pass" || failed=1
            fi
            current_svc=$(echo "$line" | sed 's/^  //; s/:$//')
            current_version=""
            current_baseurl=""
            current_auth_type=""
        elif echo "$line" | grep -q "^    version:"; then
            current_version=$(echo "$line" | awk '{print $2}' | tr -d '"')
        elif echo "$line" | grep -q "^    baseurl:"; then
            current_baseurl=$(echo "$line" | awk '{print $2}')
        elif echo "$line" | grep -q "^      type:"; then
            current_auth_type=$(echo "$line" | awk '{print $2}' | tr -d '"')
        fi
    done < <(sed -n '/^services:/,/^serviceActions:/p' ./api.yaml | head -n -1)

    # 마지막 서비스 처리
    if [ -n "$current_svc" ] && [ "$current_svc" != "mc-iam-manager" ]; then
        auth_user=""
        auth_pass=""
        if [ "$current_svc" = "mc-infra-manager" ]; then
            auth_user="${MC_INFRA_MANAGER_API_USERNAME}"
            auth_pass="${MC_INFRA_MANAGER_API_PASSWORD}"
        elif [ "$current_svc" = "mc-infra-connector" ]; then
            auth_user="${MC_INFRA_CONNECTOR_API_USERNAME}"
            auth_pass="${MC_INFRA_CONNECTOR_API_PASSWORD}"
        fi
        register_service "$current_svc" "$current_version" "$current_baseurl" \
            "${current_auth_type:-none}" "$auth_user" "$auth_pass" || failed=1
    fi

    if [ $failed -ne 0 ]; then
        return 1
    fi

    echo "Framework service registration completed"
    return 0
}

update_public_service_urls() {
    echo "Updating framework service URLs to public-accessible addresses..."

    # mc-cost-optimizer-fe: replace the internal container URL (http://mc-cost-optimizer-fe:7780)
    # with the nginx HTTPS proxy URL accessible directly from the browser.
    # /api/getapihosts returns this value as the iframe src in MCIAM_USE=true environments.
    local cost_fe_public_url="${MC_COST_OPTIMIZER_FE_PUBLIC_HOST:-http://${MC_IAM_MANAGER_PUBLIC_DOMAIN}:${MC_COST_OPTIMIZER_FE_PROXY_PORT}}"

    # mc-cost-optimizer-fe is not in the upstream api.yaml, so attempt registration first (idempotent)
    local reg_body
    reg_body=$(printf '{"name":"mc-cost-optimizer-fe","version":"v1","baseUrl":"http://mc-cost-optimizer-fe:7780","authType":"none","authUser":"","authPass":"","isActive":true}')
    local reg_resp
    reg_resp=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$reg_body" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis")
    local reg_code
    reg_code=$(echo $reg_resp | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    if [ "$reg_code" = "201" ]; then
        echo "  ✓ mc-cost-optimizer-fe registered"
    elif [ "$reg_code" = "409" ]; then
        echo "  ✓ mc-cost-optimizer-fe already registered"
    else
        echo "  ✗ Failed to register mc-cost-optimizer-fe (HTTP $reg_code)"
        return 1
    fi

    # Update baseurl to the external public URL
    local response
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X PUT \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "{\"base_url\": \"${cost_fe_public_url}\"}" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis/name/mc-cost-optimizer-fe")
    local http_code
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    local response_body
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    if [ "$http_code" = "200" ]; then
        echo "  ✓ Updated mc-cost-optimizer-fe baseurl: ${cost_fe_public_url}"
    else
        print_response "  ✗ Failed to update mc-cost-optimizer-fe (HTTP $http_code)" "$response_body"
        return 1
    fi

    # mc-workflow-manager-fe: register and update dedicated iframe nginx HTTPS proxy URL
    local wf_public_url="${MC_WORKFLOW_MANAGER_PUBLIC_HOST}"
    reg_body=$(printf '{"name":"mc-workflow-manager-fe","version":"v0.0.1","baseUrl":"http://mc-workflow-manager:18083","authType":"none","authUser":"","authPass":"","isActive":true}')
    reg_resp=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$reg_body" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis")
    reg_code=$(echo $reg_resp | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    if [ "$reg_code" = "201" ]; then
        echo "  ✓ mc-workflow-manager-fe registered"
    elif [ "$reg_code" = "409" ]; then
        echo "  ✓ mc-workflow-manager-fe already registered"
    else
        echo "  ✗ Failed to register mc-workflow-manager-fe (HTTP $reg_code)"
        return 1
    fi
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X PUT \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "{\"base_url\": \"${wf_public_url}\"}" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis/name/mc-workflow-manager-fe")
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    if [ "$http_code" = "200" ]; then
        echo "  ✓ Updated mc-workflow-manager-fe baseurl: ${wf_public_url}"
    else
        print_response "  ✗ Failed to update mc-workflow-manager-fe (HTTP $http_code)" "$response_body"
        return 1
    fi

    # mc-data-manager-fe: register and update dedicated iframe nginx HTTPS proxy URL
    local dm_public_url="${MC_DATA_MANAGER_PUBLIC_HOST}"
    reg_body=$(printf '{"name":"mc-data-manager-fe","version":"v0.0.1","baseUrl":"http://mc-data-manager:3300","authType":"none","authUser":"","authPass":"","isActive":true}')
    reg_resp=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$reg_body" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis")
    reg_code=$(echo $reg_resp | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    if [ "$reg_code" = "201" ]; then
        echo "  ✓ mc-data-manager-fe registered"
    elif [ "$reg_code" = "409" ]; then
        echo "  ✓ mc-data-manager-fe already registered"
    else
        echo "  ✗ Failed to register mc-data-manager-fe (HTTP $reg_code)"
        return 1
    fi
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X PUT \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "{\"base_url\": \"${dm_public_url}\"}" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis/name/mc-data-manager-fe")
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    if [ "$http_code" = "200" ]; then
        echo "  ✓ Updated mc-data-manager-fe baseurl: ${dm_public_url}"
    else
        print_response "  ✗ Failed to update mc-data-manager-fe (HTTP $http_code)" "$response_body"
        return 1
    fi

    # mc-application-manager-fe: register and update dedicated iframe nginx HTTPS proxy URL
    local am_public_url="${MC_APPLICATION_MANAGER_PUBLIC_HOST}"
    reg_body=$(printf '{"name":"mc-application-manager-fe","version":"v0.0.1","baseUrl":"http://mc-application-manager:18084","authType":"none","authUser":"","authPass":"","isActive":true}')
    reg_resp=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$reg_body" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis")
    reg_code=$(echo $reg_resp | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    if [ "$reg_code" = "201" ]; then
        echo "  ✓ mc-application-manager-fe registered"
    elif [ "$reg_code" = "409" ]; then
        echo "  ✓ mc-application-manager-fe already registered"
    else
        echo "  ✗ Failed to register mc-application-manager-fe (HTTP $reg_code)"
        return 1
    fi
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X PUT \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "{\"base_url\": \"${am_public_url}\"}" \
        "$MC_IAM_MANAGER_HOST/api/mcmp-apis/name/mc-application-manager-fe")
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    if [ "$http_code" = "200" ]; then
        echo "  ✓ Updated mc-application-manager-fe baseurl: ${am_public_url}"
    else
        print_response "  ✗ Failed to update mc-application-manager-fe (HTTP $http_code)" "$response_body"
        return 1
    fi

    echo "Public service URL update completed"
    return 0
}

init_cloud_resources() {
    echo "Initializing cloud resources..."
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: multipart/form-data' \
        --form "file=@./cloud-resource.yaml" \
        "$MC_IAM_MANAGER_HOST/api/resource/file/framework/all")
    print_response "Cloud resources initialization response" "$response"
    echo "Cloud resources initialized"
}

map_api_cloud_resources() {
    echo "Mapping API-Cloud resources..."
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/resource/mapping/api-cloud")
    print_response "API-Cloud resources mapping response" "$response"
    echo "API-Cloud resources mapping completed"
}


map_workspace_csp_roles() {
    echo "Mapping workspace roles to CSP IAM roles..."
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/workspace-roles/csp-mapping")
    print_response "Workspace-CSP role mapping response" "$response"
    echo "Workspace-CSP role mapping completed"
}


sync_projects() {
    echo "=== Starting Project Sync Process ==="
    echo "Target URL: $MC_IAM_MANAGER_HOST/api/setup/sync-projects"
    
    # mc-infra-manager 상태 확인
    echo "Checking mc-infra-manager availability..."
    infra_response=$(curl -s -w "HTTPSTATUS:%{http_code}" "http://mc-infra-manager:1323/tumblebug/readyz")
    infra_http_code=$(echo $infra_response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    infra_body=$(echo $infra_response | sed -e 's/HTTPSTATUS\:.*//g')
    
    echo "mc-infra-manager health check - HTTP Status: $infra_http_code"
    print_response "mc-infra-manager health check - Response" "$infra_body"
    
    if [ "$infra_http_code" != "200" ]; then
        echo "ERROR: mc-infra-manager is not healthy (HTTP $infra_http_code)"
        echo "This may cause project sync to fail"
    fi
    
    # 프로젝트 동기화 요청
    echo "Making project sync request..."
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/setup/sync-projects")
    
    # HTTP 상태 코드와 응답 본문 분리
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    
    echo "Project sync HTTP Status: $http_code"
    print_response "Project sync Response Body" "$response_body"
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to make request to project sync API"
        echo "curl exit code: $?"
        return 1
    fi
    
    # HTTP 상태 코드 확인
    if [ "$http_code" != "200" ]; then
        echo "ERROR: Project sync failed with HTTP status $http_code"
        return 1
    fi
    
    # JSON 응답 검증
    if ! echo "$response_body" | jq . > /dev/null 2>&1; then
        echo "ERROR: Invalid JSON response from project sync API"
        print_response "Raw response" "$response_body"
        return 1
    fi
    
    # 성공 여부 확인
    if echo "$response_body" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: Project sync failed with error in response"
        echo "Error details:"
        print_response "Error" "$response_body"
        return 1
    fi
    
    # 성공 시 상세 정보 출력
    echo "✓ Project sync completed successfully"
    echo "Response details:"
    print_response "Response" "$response_body"
    return 0
}

# CSP 임시자격증명 발급에 쓰는 OIDC 클라이언트(MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME)를 보장한다.
# mc-iam-manager 가 /api/initial-admin 에서 만들지만, 이전 버전 이미지·기존 설치를 위해 여기서도 확인한다.
# - 없으면 생성: confidential, Service accounts ON, Direct access grants ON, Standard flow OFF,
#   secret=MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_SECRET
# - access token aud 에 클라이언트 자신을 넣는 audience mapper 가 없으면 추가 (AWS OIDC Provider audience 일치용)
# - 이미 있으면 다른 설정은 바꾸지 않는다. 멱등.
ensure_oidc_client() {
    echo "=== Ensuring Keycloak OIDC Client ==="

    OIDC_CLIENT="$MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME"
    if [ -z "$OIDC_CLIENT" ] || [ -z "$MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_SECRET" ]; then
        echo "ERROR: MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME / MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_SECRET is not set"
        return 1
    fi

    KC_ADMIN_TOKEN=$(curl -s -X POST \
        "${MC_IAM_MANAGER_KEYCLOAK_HOST}/realms/master/protocol/openid-connect/token" \
        -H "Content-Type: application/x-www-form-urlencoded" \
        -d "grant_type=password" \
        -d "client_id=admin-cli" \
        --data-urlencode "username=${MC_IAM_MANAGER_KEYCLOAK_ADMIN}" \
        --data-urlencode "password=${MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD}" \
        | jq -r '.access_token' 2>/dev/null)

    if [ -z "$KC_ADMIN_TOKEN" ] || [ "$KC_ADMIN_TOKEN" = "null" ]; then
        echo "ERROR: Failed to obtain Keycloak admin token"
        return 1
    fi

    KC_ADMIN_URL="${MC_IAM_MANAGER_KEYCLOAK_HOST}/admin/realms/${MC_IAM_MANAGER_KEYCLOAK_REALM}"

    AUD_MAPPER=$(jq -n --arg c "$OIDC_CLIENT" '{
        name: "aud-mciam-oidc-Client",
        protocol: "openid-connect",
        protocolMapper: "oidc-audience-mapper",
        config: {"included.client.audience": $c, "id.token.claim": "false", "access.token.claim": "true"}
    }')

    CLIENT_JSON=$(curl -s "${KC_ADMIN_URL}/clients?clientId=${OIDC_CLIENT}" \
        -H "Authorization: Bearer ${KC_ADMIN_TOKEN}")
    CLIENT_ID=$(echo "$CLIENT_JSON" | jq -r '.[0].id // empty' 2>/dev/null)

    if [ -z "$CLIENT_ID" ]; then
        BODY=$(jq -n --arg c "$OIDC_CLIENT" --arg s "$MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_SECRET" --argjson m "$AUD_MAPPER" '{
            clientId: $c, name: $c, protocol: "openid-connect", enabled: true,
            publicClient: false, clientAuthenticatorType: "client-secret", secret: $s,
            serviceAccountsEnabled: true, directAccessGrantsEnabled: true,
            standardFlowEnabled: false, implicitFlowEnabled: false,
            protocolMappers: [$m]
        }')
        HTTP=$(curl -s -o /dev/null -w "%{http_code}" -X POST "${KC_ADMIN_URL}/clients" \
            -H "Authorization: Bearer ${KC_ADMIN_TOKEN}" \
            -H "Content-Type: application/json" \
            -d "$BODY")
        if [ "$HTTP" = "201" ]; then
            echo "  ✓ Created: $OIDC_CLIENT (confidential, service accounts, direct access grants, audience mapper)"
            return 0
        fi
        echo "  ✗ Failed to create $OIDC_CLIENT (HTTP $HTTP)"
        return 1
    fi

    echo "  ✓ Exists: $OIDC_CLIENT"
    HAS_MAPPER=$(echo "$CLIENT_JSON" | jq --arg c "$OIDC_CLIENT" '[.[0].protocolMappers[]? | select(.protocolMapper == "oidc-audience-mapper" and .config["included.client.audience"] == $c and .config["access.token.claim"] == "true")] | length')
    if [ "$HAS_MAPPER" = "0" ]; then
        HTTP=$(curl -s -o /dev/null -w "%{http_code}" -X POST \
            "${KC_ADMIN_URL}/clients/${CLIENT_ID}/protocol-mappers/models" \
            -H "Authorization: Bearer ${KC_ADMIN_TOKEN}" \
            -H "Content-Type: application/json" \
            -d "$AUD_MAPPER")
        if [ "$HTTP" = "201" ]; then
            echo "  ✓ Added audience mapper to $OIDC_CLIENT"
        else
            echo "  ✗ Failed to add audience mapper to $OIDC_CLIENT (HTTP $HTTP)"
            return 1
        fi
    fi

    CURRENT_SECRET=$(curl -s "${KC_ADMIN_URL}/clients/${CLIENT_ID}/client-secret" \
        -H "Authorization: Bearer ${KC_ADMIN_TOKEN}" | jq -r '.value // empty')
    if [ "$CURRENT_SECRET" != "$MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_SECRET" ]; then
        echo "  ⚠️  $OIDC_CLIENT secret differs from MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_SECRET (not changed)"
    fi
    return 0
}

configure_keycloak_client_uris() {
    echo "=== Configuring Keycloak Client Redirect URIs ==="

    if [ -z "$MC_IAM_MANAGER_PUBLIC_HOST" ]; then
        echo "ERROR: MC_IAM_MANAGER_PUBLIC_HOST is not set — cannot configure redirect URIs"
        return 1
    fi

    PUBLIC_HOST="$MC_IAM_MANAGER_PUBLIC_HOST"
    echo "Public host: $PUBLIC_HOST"

    # Keycloak admin token 발급
    KC_ADMIN_TOKEN=$(curl -s -X POST \
        "${MC_IAM_MANAGER_KEYCLOAK_HOST}/realms/master/protocol/openid-connect/token" \
        -H "Content-Type: application/x-www-form-urlencoded" \
        -d "grant_type=password" \
        -d "client_id=admin-cli" \
        -d "username=${MC_IAM_MANAGER_KEYCLOAK_ADMIN}" \
        -d "password=${MC_IAM_MANAGER_KEYCLOAK_ADMIN_PASSWORD}" \
        | jq -r '.access_token' 2>/dev/null)

    if [ -z "$KC_ADMIN_TOKEN" ] || [ "$KC_ADMIN_TOKEN" = "null" ]; then
        echo "ERROR: Failed to obtain Keycloak admin token"
        return 1
    fi
    echo "  ✓ Keycloak admin token obtained"

    KC_ADMIN_URL="${MC_IAM_MANAGER_KEYCLOAK_HOST}/admin/realms/${MC_IAM_MANAGER_KEYCLOAK_REALM}"

    # mciamClient, mciam-oidc-Client 두 클라이언트 설정
    for CLIENT_NAME in "$MC_IAM_MANAGER_KEYCLOAK_CLIENT_NAME" "$MC_IAM_MANAGER_KEYCLOAK_OIDC_CLIENT_NAME"; do
        [ -z "$CLIENT_NAME" ] && continue

        # client ID (UUID) 조회
        CLIENT_ID=$(curl -s \
            "${KC_ADMIN_URL}/clients?clientId=${CLIENT_NAME}" \
            -H "Authorization: Bearer ${KC_ADMIN_TOKEN}" \
            | jq -r '.[0].id' 2>/dev/null)

        if [ -z "$CLIENT_ID" ] || [ "$CLIENT_ID" = "null" ]; then
            echo "  ⚠️  Client not found: $CLIENT_NAME — skipping"
            continue
        fi

        # 현재 client 설정 조회 후 redirect URI 갱신
        CURRENT=$(curl -s "${KC_ADMIN_URL}/clients/${CLIENT_ID}" \
            -H "Authorization: Bearer ${KC_ADMIN_TOKEN}")

        FRONT_HOST="${MC_IAM_MANAGER_PUBLIC_DOMAIN}${MC_WEB_CONSOLE_FRONT_PORT:+:${MC_WEB_CONSOLE_FRONT_PORT}}"
        FRONT_SCHEME=$(echo "$PUBLIC_HOST" | grep -o 'https\?')
        FRONT_URI="${FRONT_SCHEME}://${FRONT_HOST}"

        UPDATED=$(echo "$CURRENT" | jq \
            --arg h "$PUBLIC_HOST" \
            --arg f "$FRONT_URI" \
            '.rootUrl = $h | .baseUrl = $h | .redirectUris = [$h + "/*", $f + "/*"] | .webOrigins = [$h, $f]')

        HTTP=$(curl -s -o /dev/null -w "%{http_code}" -X PUT \
            "${KC_ADMIN_URL}/clients/${CLIENT_ID}" \
            -H "Authorization: Bearer ${KC_ADMIN_TOKEN}" \
            -H "Content-Type: application/json" \
            -d "$UPDATED")

        if [ "$HTTP" = "204" ]; then
            echo "  ✓ Updated: $CLIENT_NAME → redirectUris=[${PUBLIC_HOST}/*, ${FRONT_URI}/*]"
        else
            echo "  ✗ Failed to update $CLIENT_NAME (HTTP $HTTP)"
        fi
    done
    return 0
}

map_workspace_projects() {
    echo "Getting workspace list..."
    
    # 워크스페이스 목록 가져오기
    workspace_response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data '{}' \
        "$MC_IAM_MANAGER_HOST/api/workspaces/list")
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to get workspace list"
        return 1
    fi
    
    print_response "Workspace list response" "$workspace_response"
    
    # 첫 번째 워크스페이스 ID 추출
    workspace_id=$(echo "$workspace_response" | jq -r '.[0].id // empty')
    
    if [ -z "$workspace_id" ] || [ "$workspace_id" = "null" ]; then
        echo "ERROR: No workspace found or failed to extract workspace ID"
        return 1
    fi
    
    echo "Using workspace ID: $workspace_id"
    
    # 프로젝트 목록 가져오기
    echo "Getting project list..."
    project_response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data '{}' \
        "$MC_IAM_MANAGER_HOST/api/projects/list")
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to get project list"
        return 1
    fi
    
    print_response "Project list response" "$project_response"
    
    # 모든 프로젝트 ID 추출 (문자열로 변환)
    project_ids=$(echo "$project_response" | jq -r '[.[].id | tostring]')
    
    if [ -z "$project_ids" ] || [ "$project_ids" = "[]" ]; then
        echo "WARNING: No projects found to assign to workspace"
        return 0
    fi
    
    echo "Found project IDs: $project_ids"
    
    # 워크스페이스에 모든 프로젝트 매핑
    json_data=$(jq -n --arg workspace_id "$workspace_id" --argjson project_ids "$project_ids" \
        '{workspaceId: $workspace_id, projectIds: $project_ids}')
    
    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$json_data" \
        "$MC_IAM_MANAGER_HOST/api/workspaces/assign/projects")
    
    # HTTP 상태 코드와 응답 본문 분리
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')
    
    echo "Workspace-Project mapping HTTP Status: $http_code"
    print_response "Workspace-Project mapping Response Body" "$response_body"
    
    # 응답 검증
    if [ $? -ne 0 ]; then
        echo "ERROR: Failed to make request to workspace-project mapping API"
        echo "curl exit code: $?"
        return 1
    fi
    
    # HTTP 상태 코드 확인
    if [ "$http_code" != "200" ]; then
        echo "ERROR: Workspace-project mapping failed with HTTP status $http_code"
        return 1
    fi
    
    # JSON 응답 검증
    if ! echo "$response_body" | jq . > /dev/null 2>&1; then
        echo "ERROR: Invalid JSON response from workspace-project mapping API"
        print_response "Raw response" "$response_body"
        return 1
    fi
    
    # 성공 여부 확인
    if echo "$response_body" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: Workspace-project mapping failed with error in response"
        echo "Error details:"
        print_response "Error" "$response_body"
        return 1
    fi
    
    echo "Workspace-Project mapping completed for workspace ID: $workspace_id"
    return 0
}

assign_platformadmin_workspace_role() {
    if [ -z "$workspace_id" ]; then
        echo "ERROR: workspace_id is not set (must run after Step 8)"
        return 1
    fi

    # 기본값: PREDEFINED_ROLE의 첫 번째 역할(관행상 admin급)을 platformAdmin의 기본
    # workspace role로 사용한다. PREDEFINED_ROLE 순서를 admin급이 첫 항목이 아니게
    # 바꾼 환경이라면 MC_IAM_MANAGER_PLATFORMADMIN_WORKSPACE_ROLE로 명시적으로 지정한다.
    if [ -n "$MC_IAM_MANAGER_PLATFORMADMIN_WORKSPACE_ROLE" ]; then
        default_role="$MC_IAM_MANAGER_PLATFORMADMIN_WORKSPACE_ROLE"
    else
        IFS=',' read -ra ROLES <<< "$PREDEFINED_ROLE"
        default_role="${ROLES[0]}"
        echo "MC_IAM_MANAGER_PLATFORMADMIN_WORKSPACE_ROLE not set, using PREDEFINED_ROLE[0]: $default_role"
    fi

    if [ -z "$default_role" ]; then
        echo "ERROR: No role found in PREDEFINED_ROLE to assign"
        return 1
    fi

    echo "Assigning workspace role '$default_role' to platformAdmin ($MC_IAM_MANAGER_PLATFORMADMIN_ID) for workspace ID: $workspace_id"

    json_data=$(jq -n \
        --arg username "$MC_IAM_MANAGER_PLATFORMADMIN_ID" \
        --arg roleName "$default_role" \
        --arg workspaceId "$workspace_id" \
        '{username: $username, roleName: $roleName, workspaceId: $workspaceId}')

    response=$(curl -s -w "HTTPSTATUS:%{http_code}" -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$json_data" \
        "$MC_IAM_MANAGER_HOST/api/roles/assign/workspace-role")

    # HTTP 상태 코드와 응답 본문 분리
    http_code=$(echo $response | tr -d '\n' | sed -e 's/.*HTTPSTATUS://')
    response_body=$(echo $response | sed -e 's/HTTPSTATUS\:.*//g')

    echo "platformAdmin workspace role assignment HTTP Status: $http_code"
    print_response "platformAdmin workspace role assignment Response Body" "$response_body"

    if [ "$http_code" != "200" ]; then
        echo "ERROR: platformAdmin workspace role assignment failed with HTTP status $http_code"
        return 1
    fi

    if ! echo "$response_body" | jq . > /dev/null 2>&1; then
        echo "ERROR: Invalid JSON response from workspace-role assignment API"
        print_response "Raw response" "$response_body"
        return 1
    fi

    if echo "$response_body" | jq -e '.error' > /dev/null 2>&1; then
        echo "ERROR: platformAdmin workspace role assignment failed with error in response"
        print_response "Error" "$response_body"
        return 1
    fi

    return 0
}

# add_sample_userrole_mapping() {
#     echo "Adding test users..."

#     #admin
#     role_id="1"
#     #platform admin user
#     user_id="1"
#     role_type="platform"
#     # ws01
#     workspace_id="1"

#     json_data=$(jq -n --arg role_id "$role_id" --arg user_id "$user_id" --arg role_type "$role_type" --arg workspace_id "$workspace_id" \
#         '{role_id: $role_id, user_id: $user_id, role_type: $role_type, workspace_id: $workspace_id}')
#     response=$(curl -s -X POST \
#         --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
#         --header 'Content-Type: application/json' \
#         --data "$json_data" \
#         "$MC_IAM_MANAGER_HOST_FOR_INIT/api/roles/assign/platform-role")

#     # 응답 검증
#     if [ $? -ne 0 ]; then
#         echo "ERROR: Failed to sync projects"
#         return 1
#     fi
    
#     echo "Test user addition response: $response"


#     echo "Test user addition completed"
#     return 0
# }

# 자동 설정 실행
echo "Starting automated setup process..."
auto_setup

# 자동 설정 완료 후 종료
if [ $? -eq 0 ]; then
    echo "Setup completed successfully!"
    exit 0
else
    echo "Setup failed with errors!"
    exit 1
fi 