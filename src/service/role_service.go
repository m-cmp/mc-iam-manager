package service

import (
	"errors"
	"fmt"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/m-cmp/mc-iam-manager/repository"
	"github.com/m-cmp/mc-iam-manager/util"
	"gorm.io/gorm"
)

// RoleService 역할 관리 서비스
type RoleService struct {
	db                  *gorm.DB
	roleRepository      *repository.RoleRepository
	menuRepository      *repository.MenuRepository
	userRepository      *repository.UserRepository
	workspaceRepository *repository.WorkspaceRepository
}

// NewRoleService 새 RoleService 인스턴스 생성
func NewRoleService(db *gorm.DB) *RoleService {
	return &RoleService{
		db:                  db,
		roleRepository:      repository.NewRoleRepository(db),
		menuRepository:      repository.NewMenuRepository(db),
		userRepository:      repository.NewUserRepository(db),
		workspaceRepository: repository.NewWorkspaceRepository(db),
	}
}

// List 역할 목록 조회
func (s *RoleService) ListRoles(req *model.RoleFilterRequest) ([]*model.RoleMaster, error) {
	return s.roleRepository.FindRoles(req)
}

// GetByID ID로 역할 조회
func (s *RoleService) GetRoleByID(roleId uint, roleType constants.IAMRoleType) (*model.RoleMaster, error) {
	return s.roleRepository.FindRoleByRoleID(roleId, roleType)
}

// GetByName Name으로 역할 조회
func (s *RoleService) GetRoleByName(roleName string, roleType constants.IAMRoleType) (*model.RoleMaster, error) {
	return s.roleRepository.FindRoleByRoleName(roleName, roleType)
}

// ExistRoleByName 이름으로 역할 존재 여부 확인 (RoleMaster와 RoleSub를 통해)
func (s *RoleService) ExistRoleByName(roleName string, roleType constants.IAMRoleType) (bool, error) {
	return s.roleRepository.ExistRoleByName(roleName, roleType)
}

// CreateRoleWithSubs 역할과 서브 타입을 함께 생성합니다.
func (s *RoleService) CreateRoleWithSubs(role *model.RoleMaster, roleSubs []model.RoleSub) (*model.RoleMaster, error) {
	return s.roleRepository.CreateRoleWithSubs(role, roleSubs)
}

// CreateRoleWithAllDependencies 역할과 모든 의존성을 트랜잭션으로 함께 생성
func (s *RoleService) CreateRoleWithAllDependencies(
	role *model.RoleMaster,
	roleSubs []model.RoleSub,
	//menuIDs []uint,
	menuIDs []string,
	cspRoles []model.CreateCspRoleRequest,
	description string,
) (*model.RoleMaster, error) {
	var createdRole *model.RoleMaster

	err := s.db.Transaction(func(tx *gorm.DB) error {
		// 1. 역할과 서브타입 생성
		roleResult, err := s.roleRepository.CreateRoleWithSubsWithTx(tx, role, roleSubs)
		if err != nil {
			return fmt.Errorf("역할과 서브타입 생성 실패: %w", err)
		}
		createdRole = roleResult

		// 2. 메뉴 매핑 생성 (Platform 역할인 경우)
		if len(menuIDs) > 0 {
			hasPlatformRole := false
			for _, roleSub := range roleSubs {
				if roleSub.RoleType == constants.RoleTypePlatform {
					hasPlatformRole = true
					break
				}
			}

			if hasPlatformRole {
				mappings := make([]*model.RoleMenuMapping, 0)
				for _, menuID := range menuIDs {
					mapping := &model.RoleMenuMapping{
						RoleID: createdRole.ID,
						MenuID: menuID,
					}
					mappings = append(mappings, mapping)
				}

				// 메뉴 매핑 생성 (트랜잭션 내에서)
				for _, mapping := range mappings {
					if err := tx.Create(mapping).Error; err != nil {
						return fmt.Errorf("메뉴 매핑 생성 실패: %w", err)
					}
				}
			}
		}

		// 3. CSP 역할 매핑 생성 (CSP 역할은 이미 생성되어 있다고 가정)
		if len(cspRoles) > 0 {
			for _, cspRole := range cspRoles {
				// CSP 역할 ID를 uint로 변환
				cspRoleID, err := util.StringToUint(cspRole.ID)
				if err != nil {
					return fmt.Errorf("잘못된 CSP 역할 ID 형식: %w", err)
				}

				// 매핑 생성 (트랜잭션 내에서)
				authMethod := constants.AuthMethodOIDC
				if cspRole.AuthMethod != "" {
					authMethod = cspRole.AuthMethod
				}
				mapping := &model.RoleMasterCspRoleMapping{
					RoleID:      createdRole.ID,
					CspRoleID:   cspRoleID,
					AuthMethod:  authMethod,
					Description: description,
				}

				if err := tx.Create(mapping).Error; err != nil {
					return fmt.Errorf("CSP 역할 매핑 생성 실패: %w", err)
				}
			}
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	return createdRole, nil
}

// UpdateRoleWithSubs 역할과 역할 서브 타입들을 함께 수정
func (s *RoleService) UpdateRoleWithSubs(role model.RoleMaster, roleTypes []constants.IAMRoleType) (*model.RoleMaster, error) {
	return s.roleRepository.UpdateRoleWithSubs(role, roleTypes)
}

// UpdateRoleWithSubsWithTx 트랜잭션 내에서 역할과 역할 서브 타입들을 함께 수정
func (s *RoleService) UpdateRoleWithSubsWithTx(tx *gorm.DB, role model.RoleMaster, roleTypes []constants.IAMRoleType) (*model.RoleMaster, error) {
	return s.roleRepository.UpdateRoleWithSubsWithTx(tx, role, roleTypes)
}

// DeleteRoleSubs 서브 타입을 삭제( master 역할은 Role 삭제에서 처리)
func (s *RoleService) DeleteRoleSubs(roleID uint, roleType []constants.IAMRoleType) error {
	return s.roleRepository.DeleteRoleSubs(roleID, roleType)
}

// DeleteRoleSubsWithTx 트랜잭션 내에서 서브 타입을 삭제
func (s *RoleService) DeleteRoleSubsWithTx(tx *gorm.DB, roleID uint, roleType []constants.IAMRoleType) error {
	return s.roleRepository.DeleteRoleSubsWithTx(tx, roleID, roleType)
}

// DeleteRoleMaster 역할 마스터 삭제
func (s *RoleService) DeleteRoleMaster(roleID uint) error {
	return s.roleRepository.DeleteRoleMaster(roleID)
}

// containsRoleType roleTypes에 target이 포함되어 있는지 확인
func containsRoleType(roleTypes []constants.IAMRoleType, target constants.IAMRoleType) bool {
	for _, rt := range roleTypes {
		if rt == target {
			return true
		}
	}
	return false
}

// DeleteRoleWithSubsAndMappings roleTypes에 해당하는 역할 서브(들)과 그 매핑(메뉴, CSP)을
// 하나의 트랜잭션으로 삭제한다. role_master는 하나의 역할이 여러 role_sub(platform/workspace/csp)를
// 동시에 가질 수 있으므로, 이 삭제로 인해 더 이상 남은 role_sub이 없을 때만 함께 삭제한다.
// 중간에 실패하면(예: 여전히 배정 중인 역할이라 FK 위반) 전체 롤백되어 부분삭제를 방지한다.
func (s *RoleService) DeleteRoleWithSubsAndMappings(roleID uint, roleTypes []constants.IAMRoleType) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		// 1. 역할-메뉴 매핑 삭제 (platform 서브를 지우는 경우만, 없으면 매칭 0건 no-op)
		if containsRoleType(roleTypes, constants.RoleTypePlatform) {
			if err := s.menuRepository.DeleteRoleMenuMappingsByRoleIDWithTx(tx, roleID); err != nil {
				return fmt.Errorf("역할 메뉴 매핑 삭제 실패: %w", err)
			}
		}

		// 2. CSP 역할 매핑 삭제 (csp 서브를 지우는 경우만, 없으면 매칭 0건 no-op)
		if containsRoleType(roleTypes, constants.RoleTypeCSP) {
			if err := s.roleRepository.DeleteRoleCspRoleMappingsWithTx(tx, roleID); err != nil {
				return fmt.Errorf("CSP 역할 매핑 삭제 실패: %w", err)
			}
		}

		// 3. 요청된 역할 서브 타입(들)만 삭제
		if err := s.roleRepository.DeleteRoleSubsWithTx(tx, roleID, roleTypes); err != nil {
			return fmt.Errorf("역할 서브 타입 삭제 실패: %w", err)
		}

		// 4. 이 role_id에 남은 role_sub이 하나도 없을 때만 role_master도 삭제
		var remaining int64
		if err := tx.Model(&model.RoleSub{}).Where("role_id = ?", roleID).Count(&remaining).Error; err != nil {
			return fmt.Errorf("남은 역할 서브 확인 실패: %w", err)
		}
		if remaining == 0 {
			if err := tx.Delete(&model.RoleMaster{}, roleID).Error; err != nil {
				return fmt.Errorf("역할 마스터 삭제 실패: %w", err)
			}
		}

		return nil
	})
}

// IsRoleAssignedToUsers 해당 역할이 roleTypes 중 platform 또는 workspace 타입으로
// 사용자에게 배정되어 있는지 확인한다. roleTypes에 없는 타입은 확인하지 않는다 —
// 예를 들어 platform 서브만 지우는 요청이라면, 같은 role_id의 workspace 배정 여부는
// 이 삭제와 무관하므로 확인 대상이 아니다.
func (s *RoleService) IsRoleAssignedToUsers(roleID uint, roleTypes []constants.IAMRoleType) (bool, error) {
	if containsRoleType(roleTypes, constants.RoleTypePlatform) {
		platformAssigned, err := s.roleRepository.ExistsUserPlatformRoleByRoleID(roleID)
		if err != nil {
			return false, err
		}
		if platformAssigned {
			return true, nil
		}
	}

	if containsRoleType(roleTypes, constants.RoleTypeWorkspace) {
		workspaceAssigned, err := s.roleRepository.ExistsUserWorkspaceRoleByRoleID(roleID)
		if err != nil {
			return false, err
		}
		if workspaceAssigned {
			return true, nil
		}
	}

	return false, nil
}

// AssignPlatformRole 플랫폼 역할 할당
func (s *RoleService) AssignPlatformRole(userID, roleID uint) error {
	// 1. 역할이 존재하는지 확인
	role, err := s.roleRepository.FindRoleByRoleID(roleID, constants.RoleTypePlatform)
	if err != nil {
		return fmt.Errorf("역할 조회 실패: %w", err)
	}
	if role == nil {
		return fmt.Errorf("역할을 찾을 수 없습니다")
	}

	// 2. 역할이 platform 타입인지 확인
	isPlatformRole := false
	for _, sub := range role.RoleSubs {
		if sub.RoleType == constants.RoleTypePlatform {
			isPlatformRole = true
			break
		}
	}
	if !isPlatformRole {
		return fmt.Errorf("플랫폼 역할이 아닙니다")
	}

	// 3. 역할 할당
	return s.roleRepository.AssignPlatformRole(userID, roleID)
}

// AssignWorkspaceRole 워크스페이스 역할 직접 배정. 직접 배정은 (사용자, 워크스페이스)당 1개다 (IAM-BUG-050).
// 다른 역할이 이미 있으면 *WorkspaceRoleConflictError, replace=true 면 한 트랜잭션에서 교체한다.
// 오류는 핸들러가 HTTP 상태로 구분한다: ErrWorkspaceNotFound·ErrUserNotFound·ErrRoleNotFound(404),
// ErrNotWorkspaceRole(400), ErrWorkspaceRoleAlreadyAssigned·ErrWorkspaceRoleConflict(409).
// 그 워크스페이스에 다른 그룹 역할이 있으면 결과의 Warnings 에 넣는다(막지 않음).
func (s *RoleService) AssignWorkspaceRole(userID, workspaceID, roleID uint, replace bool) (*WorkspaceRoleAssignResult, error) {
	workspace, err := s.workspaceRepository.FindWorkspaceByID(workspaceID)
	if err != nil {
		return nil, fmt.Errorf("failed to find workspace %d: %w", workspaceID, err)
	}
	if workspace == nil {
		return nil, fmt.Errorf("%w: id=%d", ErrWorkspaceNotFound, workspaceID)
	}

	if _, err := s.userRepository.FindUserByID(userID); err != nil {
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, fmt.Errorf("%w: id=%d", ErrUserNotFound, userID)
		}
		return nil, fmt.Errorf("failed to find user %d: %w", userID, err)
	}

	role, err := validateWorkspaceRole(s.roleRepository, roleID)
	if err != nil {
		return nil, err
	}

	var result *WorkspaceRoleAssignResult
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		r, err := assignDirectWorkspaceRole(tx, userID, workspaceID, role, replace)
		result = r
		return err
	}); err != nil {
		return nil, err
	}
	result.Warnings = directOverrideWarnings(s.db, userID, workspaceID, role.ID, role.Name)
	return result, nil
}

// RemovePlatformRole 플랫폼 역할 제거
func (s *RoleService) RemovePlatformRole(userID, roleID uint) error {
	return s.roleRepository.RemovePlatformRole(userID, roleID)
}

// TakePlatformRole 플랫폼 역할 배정을 지우고, 지운 행을 돌려준다 (없었으면 nil)
func (s *RoleService) TakePlatformRole(userID, roleID uint) (*model.UserPlatformRole, error) {
	return s.roleRepository.TakePlatformRole(userID, roleID)
}

// RestorePlatformRole TakePlatformRole 로 지운 배정을 되돌린다
func (s *RoleService) RestorePlatformRole(row *model.UserPlatformRole) error {
	return s.roleRepository.RestorePlatformRole(row)
}

// RemoveWorkspaceRole 워크스페이스 역할 제거
func (s *RoleService) RemoveWorkspaceRole(userID, workspaceID, roleID uint) error {
	return s.roleRepository.RemoveWorkspaceRole(userID, workspaceID, roleID)
}

// GetUserWorkspaceRoles 사용자의 워크스페이스 역할 목록 조회
func (s *RoleService) GetUserWorkspaceRoles(userID, workspaceID uint) ([]model.UserWorkspaceRole, error) {
	return s.roleRepository.FindUserWorkspaceRoles(userID, workspaceID)
}

// GetUserPlatformRoles 사용자의 플랫폼 역할 목록 조회
func (s *RoleService) GetUserPlatformRoles(userID uint) ([]model.RoleMaster, error) {
	return s.roleRepository.FindUserPlatformRoles(userID)
}

// GetEffectivePlatformRoles 사용자의 유효 플랫폼 역할 목록 조회 (직접 할당 + 그룹 상속)
func (s *RoleService) GetEffectivePlatformRoles(userID uint) ([]model.RoleMaster, error) {
	return s.roleRepository.FindEffectivePlatformRoles(userID)
}

// GetEffectiveWorkspaceRoles 사용자의 유효 워크스페이스 역할 목록 조회 (직접 할당 + 그룹 상속)
func (s *RoleService) GetEffectiveWorkspaceRoles(userID uint) ([]model.EffectiveWorkspaceRole, error) {
	return s.roleRepository.FindEffectiveWorkspaceRoles(userID)
}

// 있으면 update, 없으면 insert
func (s *RoleService) CreateRoleCspRoleMapping(req *model.CreateRoleMasterCspRoleMappingRequest) error {

	// 매핑 생성
	err := s.roleRepository.CreateRoleCspRoleMapping(req)
	if err != nil {
		return err
	}

	return nil
}

// CreateWorkspaceRoleCspRoleMapping 워크스페이스 역할-CSP 역할 매핑 생성
func (s *RoleService) CreateWorkspaceRoleCspRoleMapping(mapping model.CreateCspRolesMappingRequest) error {
	roleIDInt, err := util.StringToUint(mapping.RoleID)
	if err != nil {
		return fmt.Errorf("잘못된 역할 ID 형식: %w", err)
	}

	// 1. 워크스페이스 역할이 존재하는지 확인
	workspaceRole, err := s.roleRepository.FindRoleByRoleID(roleIDInt, constants.RoleTypeWorkspace)
	if err != nil {
		return fmt.Errorf("워크스페이스 역할 조회 실패: %w", err)
	}
	if workspaceRole == nil {
		return fmt.Errorf("워크스페이스 역할을 찾을 수 없습니다")
	}

	// 2. CSP 역할이 존재하는지 확인
	cspRole, err := s.roleRepository.FindRoleByRoleID(roleIDInt, constants.RoleTypeCSP)
	if err != nil {
		return fmt.Errorf("CSP 역할 조회 실패: %w", err)
	}
	if cspRole == nil {
		return fmt.Errorf("CSP 역할을 찾을 수 없습니다")
	}

	// 3. 매핑 생성
	err = s.roleRepository.CreateWorkspaceRoleCspRoleMapping(&mapping)
	if err != nil {
		return fmt.Errorf("매핑 생성 실패: %w", err)
	}

	return err
}

// DeleteWorkspaceRoleCspRoleMapping 워크스페이스 역할-CSP 역할 매핑 삭제
func (s *RoleService) DeleteRoleCspRoleMapping(roleID uint, cspRoleID uint, cspType constants.AuthMethod) error {
	return s.roleRepository.DeleteRoleCspRoleMapping(roleID, cspRoleID, cspType)
}

// 해당 Role 과 매핑된 모든 csp 역할 매핑 삭제 ( csp 역할을 삭제하는 것은 아님)
func (s *RoleService) DeleteRoleCspRoleMappingsByRoleId(roleID uint) error {
	return s.roleRepository.DeleteRoleCspRoleMappings(roleID)
}

// DeleteRoleCspRoleMappingsByCspRoleID 해당 csp_role_id를 참조하는 모든 매핑 삭제 (CspRole 레코드 삭제 전 선행 작업)
func (s *RoleService) DeleteRoleCspRoleMappingsByCspRoleID(cspRoleID uint) error {
	return s.roleRepository.DeleteRoleCspRoleMappingsByCspRoleID(cspRoleID)
}

// ListWorkspaceRoleCspRoleMappings 워크스페이스 역할-CSP 역할 매핑 목록 조회
func (s *RoleService) ListWorkspaceRoleCspRoleMappings(req *model.RoleMasterCspRoleMappingRequest) ([]*model.RoleMasterCspRoleMapping, error) {
	return s.roleRepository.FindWorkspaceRoleCspRoleMappings(req)
}

// ListWorkspaceRoleCspRoleMappings 워크스페이스 역할-CSP 역할 매핑 목록 조회
func (s *RoleService) ListRoleCspRoleMappings(req *model.RoleMasterCspRoleMappingRequest) ([]*model.RoleMasterCspRoleMapping, error) {
	return s.roleRepository.FindRoleMasterCspRoleMappings(req)
}

func (s *RoleService) GetCspRoleByID(cspRoleId uint) (*model.CspRole, error) {
	return s.roleRepository.FindCspRoleById(cspRoleId)
}

func (s *RoleService) GetCspRoleByName(cspRoleName string) (*model.CspRole, error) {
	return s.roleRepository.FindCspRoleByName(cspRoleName)
}

// GetWorkspaceRoleCspRoleMappings 역할-CSP 역할 매핑 목록 조회. 1개 master Role에 여러개의 csp Role이 나온다.
func (s *RoleService) GetRoleCspRoleMappings(req *model.RoleMasterCspRoleMappingRequest) (*model.RoleMasterCspRoleMapping, error) {
	// 단건 return
	mappings, err := s.roleRepository.FindRoleMasterCspRoleMappings(req)
	if err != nil {
		return nil, err
	}

	if len(mappings) == 0 {
		return nil, nil
	}

	return mappings[0], nil
}

// GetUsersByWorkspaceID 워크스페이스에 속한 사용자 목록을 조회합니다.
func (s *RoleService) ListWorkspaceUsersAndRoles(req model.WorkspaceFilterRequest) ([]*model.WorkspaceWithUsersAndRoles, error) {
	// 워크스페이스 존재 여부 확인
	workspaceUsers, err := s.roleRepository.FindWorkspaceWithUsersRoles(req)
	if err != nil {
		return nil, err
	}

	return workspaceUsers, nil
}

// GetUsersAndRolesByWorkspaceID 워크스페이스에 속한 사용자와 역할 조회 : 사용자기준
func (s *RoleService) ListUsersAndRolesWithWorkspaces(req model.WorkspaceFilterRequest) ([]*model.UserWorkspaceRole, error) {

	userRoleWorkspaces, err := s.roleRepository.FindUsersAndRolesWithWorkspaces(req)
	if err != nil {
		return nil, err
	}

	return userRoleWorkspaces, nil
}

// GetWorkspaceRoles 워크스페이스의 모든 역할 목록 조회 Role만
func (s *RoleService) ListWorkspaceRoles(req *model.RoleFilterRequest) ([]*model.RoleMaster, error) {
	roles, err := s.roleRepository.FindRoles(req)
	if err != nil {
		return nil, err
	}

	return roles, nil
}

// IsAssignedPlatformRole 사용자에게 특정 플랫폼 역할이 할당되어 있는지 확인
func (s *RoleService) IsAssignedPlatformRole(userID uint, roleID uint) (bool, error) {
	return s.roleRepository.IsAssignedPlatformRole(userID, roleID)
}
func (s *RoleService) IsAssignedWorkspaceRole(userID uint, roleID uint) (bool, error) {
	return s.roleRepository.IsAssignedWorkspaceRole(userID, roleID)
}
func (s *RoleService) IsAssignedRole(userID uint, roleID uint, roleType constants.IAMRoleType) (bool, error) {
	return s.roleRepository.IsAssignedRole(userID, roleID, roleType)
}

// AddRoleSub RoleSub만 추가 (중복 체크 포함)
func (s *RoleService) AddRoleSub(roleID uint, roleSub *model.RoleSub) error {
	return s.roleRepository.CreateRoleSub(roleID, roleSub)
}

func (s *RoleService) AddCspRolesMapping(req *model.CreateRoleMasterCspRoleMappingRequest) error {
	return s.roleRepository.CreateRoleCspRoleMapping(req)
}

// RoleMaster와 연결된 것들. 사용자, csp역할, 워크스페이스 역할 모두 조회
func (s *RoleService) ListRoleMasterMappings(req *model.FilterRoleMasterMappingRequest) ([]*model.RoleMasterMapping, error) {
	return s.roleRepository.FindRoleMasterMappings(req)
}

// RoleMaster와 연결된 것들. 사용자, csp역할, 워크스페이스 역할 모두 조회
func (s *RoleService) GetRoleMasterMappings(req *model.FilterRoleMasterMappingRequest) (*model.RoleMasterMapping, error) {
	mappings, err := s.roleRepository.FindRoleMasterMappings(req)
	if err != nil {
		return nil, err
	}

	if len(mappings) == 0 {
		return nil, nil
	}

	return mappings[0], nil
}

// RoleCspMapping Master Role 에 걸린 CSP Role 매핑 한 건과 그 CspRole 이름·타입
type RoleCspMapping struct {
	CspRoleID     uint                 `gorm:"column:csp_role_id"`
	AuthMethod    constants.AuthMethod `gorm:"column:auth_method"`
	CspRoleName   string               `gorm:"column:csp_role_name"`
	CspType       string               `gorm:"column:csp_type"`
	IamIdentifier string               `gorm:"column:iam_identifier"`
}

// ListRoleCspMappings Master Role 의 CSP Role 매핑 목록 (PUT 변경분 계산용)
func (s *RoleService) ListRoleCspMappings(roleID uint) ([]RoleCspMapping, error) {
	var rows []RoleCspMapping
	err := s.db.Table((model.RoleMasterCspRoleMapping{}).TableName()+" AS m").
		Select("m.csp_role_id, m.auth_method, c.name AS csp_role_name, c.csp_type, c.iam_identifier").
		Joins("JOIN "+(model.CspRole{}).TableName()+" AS c ON c.id = m.csp_role_id").
		Where("m.role_id = ?", roleID).
		Scan(&rows).Error
	return rows, err
}
