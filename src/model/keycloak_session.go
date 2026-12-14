package model

// KeycloakSessionSettings realm 의 토큰·세션 수명 (초). Keycloak 의 realm 설정 이름을 그대로 쓴다
type KeycloakSessionSettings struct {
	AccessTokenLifespan   int `json:"accessTokenLifespan" example:"1800"`
	SsoSessionIdleTimeout int `json:"ssoSessionIdleTimeout" example:"3600"`
	SsoSessionMaxLifespan int `json:"ssoSessionMaxLifespan" example:"36000"`
	// 0 이면 SSO Session 값을 따른다
	ClientSessionIdleTimeout int `json:"clientSessionIdleTimeout" example:"0"`
	ClientSessionMaxLifespan int `json:"clientSessionMaxLifespan" example:"0"`
}

// KeycloakSessionResponse 조회 응답
type KeycloakSessionResponse struct {
	KeycloakSessionSettings
	Warnings []string `json:"warnings"`
}

// UpdateKeycloakSessionRequest 변경 요청. SSO Session Idle 만 바꿀 수 있다
type UpdateKeycloakSessionRequest struct {
	SsoSessionIdleTimeout *int `json:"ssoSessionIdleTimeout" example:"3600" validate:"required"`
}

// UpdateKeycloakSessionResponse 변경 응답. 값이 이미 같으면 changed 가 false 다
type UpdateKeycloakSessionResponse struct {
	KeycloakSessionResponse
	PreviousSsoSessionIdleTimeout int  `json:"previousSsoSessionIdleTimeout" example:"1800"`
	Changed                       bool `json:"changed"`
}
