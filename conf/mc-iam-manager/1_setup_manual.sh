#!/bin/bash

source ../../.env

# This script runs on the host, where the container-internal MC_IAM_MANAGER_HOST from .env
# (http://mc-iam-manager:5000) does not resolve. Call the published port instead;
# set MC_IAM_MANAGER_MANUAL_HOST to use another address.
MC_IAM_MANAGER_HOST="${MC_IAM_MANAGER_MANUAL_HOST:-http://localhost:${MC_IAM_MANAGER_PORT:-5000}}"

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

# print_auth_response <제목> <응답 본문>: 로그인·초기 설정용. 서버가 쓰는 고정 문구일 때만 보여 준다. 항상 0 을 돌려준다.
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

init_platform_admin() {
    echo "Initializing platform admin..."
    
    # 환경 변수 사용
    json_data=$(jq -n \
        --arg email "$MC_IAM_MANAGER_PLATFORMADMIN_EMAIL" \
        --arg password "$MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD" \
        --arg username "$MC_IAM_MANAGER_PLATFORMADMIN_ID" \
        '{email: $email, password: $password, username: $username}')
    
    response=$(curl -s -X POST \
        --header 'Content-Type: application/json' \
        --data "$json_data" \
        "$MC_IAM_MANAGER_HOST/api/initial-admin")
    print_auth_response "Platform admin initialization response" "$response"
}

login() {
    read -p "Enter the platformadmin ID: " MC_IAM_MANAGER_PLATFORMADMIN_ID
    read -s -p "Enter the platformadmin password: " MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD
    echo
    response=$(curl --location --silent --header 'Content-Type: application/json' --data '{
        "id":"'"$MC_IAM_MANAGER_PLATFORMADMIN_ID"'",
        "password":"'"$MC_IAM_MANAGER_PLATFORMADMIN_PASSWORD"'"
    }' "$MC_IAM_MANAGER_HOST/api/auth/login")
    
    print_auth_response "Login response" "$response"
    
    # 디버깅: jq가 설치되어 있는지 확인
    if ! command -v jq &> /dev/null; then
        echo "ERROR: jq is not installed. Please install jq first."
        return 1
    fi
    
    # 디버깅: 응답이 유효한 JSON인지 확인
    if ! echo "$response" | jq . > /dev/null 2>&1; then
        echo "ERROR: Invalid JSON response"
        print_auth_response "Raw response" "$response"
        return 1
    fi
    
    # 디버깅: access_token 필드가 있는지 확인
    if ! echo "$response" | jq -e '.access_token' > /dev/null 2>&1; then
        echo "ERROR: access_token field not found in response"
        return 1
    fi
    
    MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN="$(echo "$response" | jq -r '.access_token')"
    
    # 디버깅: 토큰이 제대로 추출되었는지 확인
    if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ] || [ "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" = "null" ]; then
        echo "ERROR: Failed to extract access token"
        return 1
    fi
    
    echo "Access token extracted successfully"
    echo "Login successful"
}

init_predefined_roles() {
    echo "Initializing platform roles..."
    IFS=',' read -ra ROLES <<< "$PREDEFINED_ROLE"
    for role in "${ROLES[@]}"; do
        echo "Creating role: $role"
        json_data=$(jq -n --arg name "$role" --arg description "$role Role" \
            '{name: $name, description: $description, role_types: ["workspace", "platform"]}')
        response=$(curl -s -X POST \
            --header 'Content-Type: application/json' \
            --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
            --data "$json_data" \
            "$MC_IAM_MANAGER_HOST/api/roles")
        print_response "Response for role $role" "$response"
    done
    echo "Platform roles initialized"
}

init_menu() {
    echo "Initializing menu data..."
    wget -q -O ./menu.yaml "$MC_WEB_CONSOLE_MENUYAML"
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/setup/initial-menus")
    print_response "Menu initialization response" "$response"
    echo "Menu data initialized"

    # Also seed role-menu permissions from YAML after menus are loaded
    init_menu_permissions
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
    wget -q -O ./api.yaml "$MC_ADMIN_CLI_APIYAML"
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        "$MC_IAM_MANAGER_HOST/api/setup/sync-mcmp-apis")
    print_response "API resources initialization response" "$response"
    echo "API resources initialized"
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

map_workspace_projects() {
    read -p "Enter workspace ID: " workspace_id
    json_data=$(jq -n --arg workspace_id "$workspace_id" --arg all_projects "true" \
        '{workspace_id: $workspace_id, all_projects: $all_projects}')
    response=$(curl -s -X POST \
        --header "Authorization: Bearer $MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" \
        --header 'Content-Type: application/json' \
        --data "$json_data" \
        "$MC_IAM_MANAGER_HOST/api/workspaces/projects/mapping")
    print_response "Workspace-Project mapping response" "$response"
    echo "Workspace-Project mapping completed"
}

while true; do
    echo "Select an option:"
    echo "0. Exit"
    echo "1. Init Platform And PlatformAdmin"
    echo "2. PlatformAdmin Login"
    echo "3. Init Role Data"
    echo "4. Init Menu Data (includes YAML role-menu permissions)"
    echo "4a. Init Menu Role Permissions (YAML) (re-seed only)"
    echo "5. Init API Resource Data"
    echo "6. Init Cloud Resource Data"
    echo "7. Map API-Cloud Resources"
    echo "8. Init Workspace Roles"
    echo "9. Map Workspace-CSP Roles"
    echo "10. Sync Projects"
    echo "11. Map Workspace-All Projects"
    
    read -p "Enter your choice (0-8): " choice
    
    case $choice in
        0)
            echo "Exiting..."
            exit 0
            ;;
        1)
            init_platform_admin
            ;;
        2)
            login
            ;;
        3)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                init_predefined_roles
            fi
            ;;
        4)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                init_menu
            fi
            ;;
        4a)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                init_menu_permissions
            fi
            ;;
        5)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                init_api_resources
            fi
            ;;
        7)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                init_cloud_resources
            fi
            ;;
        8)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                map_api_cloud_resources
            fi
            ;;
        9)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 2)"
            else
                map_workspace_csp_roles
            fi
            ;;
        10)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 1)"
            else
                sync_projects
            fi
            ;;
        11)
            if [ -z "$MC_IAM_MANAGER_PLATFORMADMIN_ACCESSTOKEN" ]; then
                echo "Please login first (option 1)"
            else
                map_workspace_projects
            fi
            ;;
        *)
            echo "Invalid option. Please try again."
            ;;
    esac
    
    echo
done 