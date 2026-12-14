package model

import "time"

// ValidationStepStatus 단계별 상태값
type ValidationStepStatus string

const (
	ValidationStepOk      ValidationStepStatus = "ok"
	ValidationStepFailed  ValidationStepStatus = "failed"
	ValidationStepSkipped ValidationStepStatus = "skipped"
)

// ValidationStep 단일 검증 단계 결과
type ValidationStep struct {
	Step        int                  `json:"step"`                  // 순번 (1부터)
	Name        string               `json:"name"`                  // 단계명
	Status      ValidationStepStatus `json:"status"`                 // ok | failed | skipped
	Detail      string               `json:"detail"`                 // 수행 내역 또는 오류 안내 (skipped면 "")
	Remediation *RemediationGuide    `json:"remediation,omitempty"` // failed일 때만, CSP 콘솔에서의 조치 방법
}

// RemediationGuide 검증 실패 단계에 대한 구조화된 설정 방안
type RemediationGuide struct {
	Summary      string   `json:"summary"`                // 한 줄 요약
	ConsoleSteps []string `json:"consoleSteps,omitempty"` // CSP 콘솔/CLI 조작 순서
	Template     string   `json:"template,omitempty"`     // 선택: Trust Policy JSON 등 복사-붙여넣기 템플릿
	DocsRef      string   `json:"docsRef,omitempty"`      // 선택: 참고 문서 링크
}

// CspValidationRequest 검증 요청
type CspValidationRequest struct {
	WorkspaceID string `json:"workspaceId"` // 대상 워크스페이스 ID
	CspType     string `json:"cspType"`     // CSP 유형 (aws, gcp, ...)
	AuthMethod  string `json:"authMethod"`  // 인증방식 (OIDC, SAML, SECRET_KEY)
	Region      string `json:"region,omitempty"` // 리전 (선택). 없으면 대상 CSP 계정의 account_info.region
}

// CspValidationResponse 검증 응답 — 실패 여부와 무관하게 모든 단계 포함
type CspValidationResponse struct {
	Valid       bool               `json:"valid"`
	CspType     string             `json:"cspType"`
	AuthMethod  string             `json:"authMethod"`
	FailedStep  int                `json:"failedStep"`           // 0=전체성공, N=N번 단계 실패
	Error       string             `json:"error,omitempty"`
	Steps       []ValidationStep   `json:"steps"`                // 항상 전체 단계 포함
	Credentials *CredentialSummary `json:"credentials,omitempty"` // valid=true일 때만
	// UsedRole 진단에 사용한 워크스페이스 역할과 출처 (발급과 같은 결정 규칙). 역할이 없으면 생략
	UsedRole *UsedWorkspaceRole `json:"usedRole,omitempty"`
	// Region·RegionSource 발급 단계에서 쓴 region 과 출처(request|account|default|none). 발급 단계까지 가지 않으면 생략
	Region       string   `json:"region,omitempty"`
	RegionSource string   `json:"regionSource,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// CredentialSummary 발급된 자격증명 요약 (secret은 미포함)
type CredentialSummary struct {
	AccessKeyId string    `json:"accessKeyId"`
	Expiration  time.Time `json:"expiration"`
}
