package aws

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/m-cmp/mc-iam-manager/csp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// skipIfNotAWSIntegration 실제 AWS STS/IAM 연동이 필요한 테스트는 명시적 opt-in이 없으면 건너뜀.
// (INTEGRATION_TEST 게이트(csp_credential_integration_test.go)와 동일한 취지의 관례를 따르되,
//
//	DB뿐 아니라 실제 AWS 자격증명/토큰이 필요하다는 점을 명확히 하기 위해 별도 env var 사용)
func skipIfNotAWSIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AWS_INTEGRATION_TEST") != "1" {
		t.Skip("AWS_INTEGRATION_TEST=1 이 설정되지 않아 실제 AWS STS/IAM 연동 테스트를 건너뜁니다")
	}
}

// WorkspaceRole 테스트용 워크스페이스 역할 모델
type WorkspaceRole struct {
	ID          uint   `gorm:"primaryKey"`
	WorkspaceID string `gorm:"column:workspace_id"`
}

// WorkspaceRoleCSPRoleMapping 테스트용 워크스페이스 역할-CSP 역할 매핑 모델
type WorkspaceRoleCSPRoleMapping struct {
	ID              uint   `gorm:"primaryKey"`
	WorkspaceRoleID uint   `gorm:"column:workspace_role_id"`
	CSPType         string `gorm:"column:csp_type"`
	RoleARN         string `gorm:"column:role_arn"`
}

func setupTestDB(t *testing.T) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)

	// 테스트용 테이블 생성
	err = db.AutoMigrate(&WorkspaceRole{}, &WorkspaceRoleCSPRoleMapping{})
	require.NoError(t, err)

	// 테스트 데이터 삽입
	workspaceRole := &WorkspaceRole{
		ID:          1,
		WorkspaceID: "e2464ed3-8d96-4c5e-84ad-22c22de38576", // JWT의 sub 값과 일치
	}
	err = db.Create(workspaceRole).Error
	require.NoError(t, err)

	cspRoleMapping := &WorkspaceRoleCSPRoleMapping{
		ID:              1,
		WorkspaceRoleID: 1,
		CSPType:         "AWS",
		RoleARN:         "arn:aws:iam::123456789012:role/mciam_viewer",
	}
	err = db.Create(cspRoleMapping).Error
	require.NoError(t, err)

	return db
}

// TestAWSIAMClient 실제 AWS STS(AssumeRoleWithWebIdentity) + IAM(GetRole) 연동 통합 테스트.
//
// 이 테스트는 순수 단위 테스트가 아니라 실제 AWS 계정에 대한 종단 검증이다:
//   - NewAWSIAMClient 는 내부적으로 getSecurityToken() 을 호출해 실제 AWS STS 엔드포인트에
//     AssumeRoleWithWebIdentity 요청을 보낸다 (WebIdentityToken 이 만료/무효면 여기서 실패한다).
//   - GetRole 은 실제 AWS IAM API를 호출하며, 대상 계정에 "mciam-csp-role-manager" 라는
//     이름의 역할이 실제로 존재해야 한다.
//
// 실행 방법:
//
//	AWS_INTEGRATION_TEST=1 go test ./csp/aws/... -run TestAWSIAMClient -v
//
// 아래 환경변수가 모두 필요하다. 하나라도 없으면 건너뛴다 (코드에 기본값을 두지 않는다):
//
//	AWS_TEST_ROLE_ARN           : AssumeRoleWithWebIdentity 대상 역할 ARN
//	AWS_TEST_WEB_IDENTITY_TOKEN : 그 역할이 신뢰하는 IdP 가 발급한 유효한 토큰
func TestAWSIAMClient(t *testing.T) {
	skipIfNotAWSIntegration(t)

	roleARN := os.Getenv("AWS_TEST_ROLE_ARN")
	token := os.Getenv("AWS_TEST_WEB_IDENTITY_TOKEN")
	if roleARN == "" || token == "" {
		t.Skip("AWS_TEST_ROLE_ARN, AWS_TEST_WEB_IDENTITY_TOKEN 이 설정되지 않아 건너뜁니다")
	}

	config := &csp.IAMClientConfig{
		Region:           "ap-northeast-2",
		RoleARN:          roleARN,
		WebIdentityToken: token,
		WorkspaceTicket:  "dummy-ticket",
		Timeout:          300 * time.Second,
	}

	// db 는 NewAWSIAMClient/AWSIAMClient의 어떤 메서드에서도 참조되지 않고 구조체에 저장만 된다
	// (grep 결과 c.db 사용처 없음). WorkspaceRoleCSPRoleMapping SQLite 픽스처는 죽은 셋업이었으므로
	// 제거하고 nil 을 전달한다.
	client, err := NewAWSIAMClient(config, nil)
	require.NoError(t, err)
	require.NotNil(t, client)

	ctx := context.Background()

	t.Run("GetRole", func(t *testing.T) {
		role, err := client.GetRole(ctx, "mciam-csp-role-manager")
		assert.NoError(t, err)
		assert.NotNil(t, role)
	})
}

// TC-IAM-VALIDATE-01: RoleARN 미설정 시 오류 반환
func TestNewAWSIAMClient_MissingRoleARN(t *testing.T) {
	db := setupTestDB(t)
	cfg := &csp.IAMClientConfig{
		Region:           "ap-northeast-2",
		WebIdentityToken: "dummy-token",
		RoleARN:          "",
	}
	_, err := NewAWSIAMClient(cfg, db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "role ARN is required")
}

// TC-IAM-VALIDATE-02: WebIdentityToken 미설정 시 오류 반환
func TestNewAWSIAMClient_MissingWebIdentityToken(t *testing.T) {
	db := setupTestDB(t)
	cfg := &csp.IAMClientConfig{
		Region:           "ap-northeast-2",
		WebIdentityToken: "",
		RoleARN:          "arn:aws:iam::123456789012:role/test-role",
	}
	_, err := NewAWSIAMClient(cfg, db)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "web identity token is required")
}
