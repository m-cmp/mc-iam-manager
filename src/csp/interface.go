package csp

import (
	"context"
	"time"
)

// RolePolicy IAM 역할 정책
type RolePolicy struct {
	Version   string                `json:"Version"`
	Statement []RolePolicyStatement `json:"Statement"`
}

// RolePolicyStatement IAM 역할 정책 문장
type RolePolicyStatement struct {
	Effect    string     `json:"Effect"`
	Action    []string   `json:"Action"`
	Resource  []string   `json:"Resource"`
	Principal *Principal `json:"Principal,omitempty"`
}

// Principal IAM 역할 정책의 주체
type Principal struct {
	Service []string `json:"Service,omitempty"`
	AWS     []string `json:"AWS,omitempty"`
}

// Role IAM 역할 정보
type Role struct {
	Name        string
	Description string
	Policy      *RolePolicy
	Tags        map[string]string
}

// IAMClient CSP IAM 작업을 위한 인터페이스
type IAMClient interface {
	// CreateRole IAM 역할 생성
	CreateRole(ctx context.Context, role *Role) error

	// DeleteRole IAM 역할 삭제
	DeleteRole(ctx context.Context, roleName string) error

	// GetRole IAM 역할 정보 조회
	GetRole(ctx context.Context, roleName string) (*Role, error)

	// UpdateRole IAM 역할 정보 수정
	UpdateRole(ctx context.Context, role *Role) error

	// AttachRolePolicy IAM 역할에 정책 연결
	AttachRolePolicy(ctx context.Context, roleName string, policyArn string) error

	// DetachRolePolicy IAM 역할에서 정책 분리
	DetachRolePolicy(ctx context.Context, roleName string, policyArn string) error
}

// IAMClientConfig IAM 클라이언트 설정
type IAMClientConfig struct {
	Region           string
	CredentialsFile  string
	Profile          string
	Timeout          time.Duration
	RoleARN          string
	WebIdentityToken string
	WorkspaceTicket  string
}

// AssumeRoleConfig STS AssumeRole 요청 설정
type AssumeRoleConfig struct {
	RoleArn          string            `json:"role_arn"`
	RoleSessionName  string            `json:"role_session_name"`
	WebIdentityToken string            `json:"web_identity_token,omitempty"`
	DurationSeconds  int32             `json:"duration_seconds,omitempty"`
	ExternalID       string            `json:"external_id,omitempty"`
	Policy           string            `json:"policy,omitempty"`
	PolicyArns       []string          `json:"policy_arns,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
}

// CredentialResponse 임시 자격 증명 응답
type CredentialResponse struct {
	AccessKeyID     string    `json:"access_key_id"`
	SecretAccessKey string    `json:"secret_access_key"`
	SessionToken    string    `json:"session_token"`
	Expiration      time.Time `json:"expiration"`
	Provider        string    `json:"provider"`
}

// CredentialService CSP 자격 증명 서비스 인터페이스
type CredentialService interface {
	// AssumeRoleWithWebIdentity OIDC 토큰으로 역할 인수
	AssumeRoleWithWebIdentity(ctx context.Context, config *AssumeRoleConfig) (*CredentialResponse, error)

	// AssumeRoleWithSAML SAML assertion으로 역할 인수
	AssumeRoleWithSAML(ctx context.Context, config *AssumeRoleConfig, samlAssertion string) (*CredentialResponse, error)

	// AssumeRole Secret Key로 역할 인수
	AssumeRole(ctx context.Context, config *AssumeRoleConfig) (*CredentialResponse, error)

	// ValidateCredentials 자격 증명 유효성 검증
	ValidateCredentials(ctx context.Context, credentials map[string]string) error

	// GetCspType CSP 타입 반환
	GetCspType() string
}
