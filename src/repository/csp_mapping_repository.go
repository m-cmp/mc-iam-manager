package repository

import (
	"context"
	"errors"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"gorm.io/gorm"
)

var (
	ErrCspMappingNotFound      = errors.New("CSP 역할 매핑을 찾을 수 없습니다")
	ErrCspMappingAlreadyExists = errors.New("이미 존재하는 CSP 역할 매핑입니다")
	// ErrAmbiguousCspRoleMapping 조건에 맞는 매핑 대상 CspRole 이 2개 이상이라 하나를 고를 수 없음
	ErrAmbiguousCspRoleMapping = errors.New("multiple CSP roles are mapped for this role, CSP type and auth method — cannot choose one")
)

// CspMappingRepository CSP 매핑 레포지토리
type CspMappingRepository struct {
	db *gorm.DB
}

// NewCspMappingRepository 새 CspMappingRepository 인스턴스 생성
func NewCspMappingRepository(db *gorm.DB) *CspMappingRepository {
	return &CspMappingRepository{db: db}
}

// FindCspRoleMappingsByRoleIDAndCspType 플랫폼 역할 ID, CSP 타입, 인증방식으로 CSP 역할 매핑 조회.
// authMethod가 비어 있으면 인증방식 무관으로 찾는다. 대상 CspRole 이 2개 이상이면 임의로 고르지 않고
// ErrAmbiguousCspRoleMapping 을 반환한다.
// 역할에 csp Sub(role_type=csp)가 없으면 CSP 역할로 동작하지 않으므로, 매핑이 남아 있어도 찾지 않는다.
func (r *CspMappingRepository) FindCspRoleMappingsByRoleIDAndCspType(roleID uint, cspType string, authMethod string) (*model.RoleMasterCspRoleMapping, error) {
	var mappings []*model.RoleMasterCspRoleMapping
	q := r.db.
		Joins("JOIN mcmp_role_csp_roles ON mcmp_role_csp_roles.id = mcmp_role_csp_role_mappings.csp_role_id").
		Joins("JOIN mcmp_role_subs ON mcmp_role_subs.role_id = mcmp_role_csp_role_mappings.role_id AND mcmp_role_subs.role_type = ?", constants.RoleTypeCSP).
		Where("mcmp_role_csp_role_mappings.role_id = ? AND mcmp_role_csp_roles.csp_type = ?", roleID, cspType)

	if authMethod != "" {
		q = q.Where("mcmp_role_csp_role_mappings.auth_method = ?", authMethod)
	}

	if err := q.Find(&mappings).Error; err != nil {
		return nil, err
	}

	if len(mappings) == 0 {
		return nil, nil
	}
	for _, m := range mappings[1:] {
		if m.CspRoleID != mappings[0].CspRoleID {
			return nil, ErrAmbiguousCspRoleMapping
		}
	}

	// 매핑을 반환하고 CspRoles 배열을 채움
	targetMapping := mappings[0]

	// CspRoles 배열을 채우기 위해 CspRole 정보를 조회 (CspIdpConfig 포함)
	var cspRole model.CspRole
	// CspAccount: 발급·진단의 기본 region(account_info.region) 결정에 쓴다 (IAM-BUG-065)
	if err := r.db.Preload("CspIdpConfig.CspAccount").Preload("CspAccount").Where("id = ?", targetMapping.CspRoleID).First(&cspRole).Error; err != nil {
		if err != gorm.ErrRecordNotFound {
			return nil, err
		}
		targetMapping.CspRoles = []*model.CspRole{}
	} else {
		targetMapping.CspRoles = []*model.CspRole{&cspRole}
	}

	return targetMapping, nil
}

// // CreateWorkspaceRoleCspRoleMapping 워크스페이스 역할과 CSP 역할 매핑 생성
// func (r *CspMappingRepository) CreateWorkspaceRoleCspRoleMapping(ctx context.Context, mapping *model.RoleMasterCspRoleMapping) error {
// 	result := r.db.WithContext(ctx).Create(mapping)
// 	if result.Error != nil {
// 		if r.db.WithContext(ctx).Where(
// 			"workspace_role_id = ? AND auth_method = ? AND csp_role_id = ?",
// 			mapping.RoleID,
// 			mapping.AuthMethod,
// 			mapping.CspRoleID,
// 		).First(&model.RoleMasterCspRoleMapping{}).Error == nil {
// 			return ErrCspMappingAlreadyExists
// 		}
// 		return result.Error
// 	}
// 	return nil
// }

// DeleteWorkspaceRoleCspRoleMapping 워크스페이스 역할과 CSP 역할 매핑 삭제
func (r *CspMappingRepository) DeleteWorkspaceRoleCspRoleMapping(ctx context.Context, workspaceRoleID uint, cspType string, cspRoleID string) error {
	result := r.db.WithContext(ctx).Where(
		"workspace_role_id = ? AND csp_type = ? AND csp_role_id = ?",
		workspaceRoleID,
		cspType,
		cspRoleID,
	).Delete(&model.RoleMasterCspRoleMapping{})

	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrCspMappingNotFound
	}
	return nil
}

// UpdateWorkspaceRoleCspRoleMapping 워크스페이스 역할 - CSP 역할 매핑 수정
func (r *CspMappingRepository) UpdateWorkspaceRoleCspRoleMapping(mapping *model.RoleMasterCspRoleMapping) error {
	return r.db.Save(mapping).Error
}

// GetByCspID CSP ID로 매핑 조회
func (r *CspMappingRepository) GetCspRoleMappingByCspID(cspID uint) ([]*model.RoleMasterCspRoleMapping, error) {
	var mappings []*model.RoleMasterCspRoleMapping
	err := r.db.Where("csp_id = ?", cspID).Find(&mappings).Error
	if err != nil {
		return nil, err
	}
	return mappings, err
}

// GetByPermissionID 권한 ID로 매핑 조회
func (r *CspMappingRepository) GetCspRoleMappingByPermissionID(permissionID uint) ([]*model.RoleMasterCspRoleMapping, error) {
	var mappings []*model.RoleMasterCspRoleMapping
	err := r.db.Where("permission_id = ?", permissionID).Find(&mappings).Error
	if err != nil {
		return nil, err
	}
	return mappings, err
}

// DeleteByCspID CSP ID로 매핑 삭제
func (r *CspMappingRepository) DeleteCspRoleMappingByCspID(cspID uint) error {
	return r.db.Where("csp_id = ?", cspID).Delete(&model.RoleMasterCspRoleMapping{}).Error
}

// DeleteByPermissionID 권한 ID로 매핑 삭제
func (r *CspMappingRepository) DeleteCspRoleMappingByPermissionID(permissionID uint) error {
	return r.db.Where("permission_id = ?", permissionID).Delete(&model.RoleMasterCspRoleMapping{}).Error
}

// DeleteByCspIDAndPermissionID CSP ID와 권한 ID로 매핑 삭제
func (r *CspMappingRepository) DeleteCspRoleMappingByCspIDAndPermissionID(cspID, permissionID uint) error {
	return r.db.Where("csp_id = ? AND permission_id = ?", cspID, permissionID).Delete(&model.RoleMasterCspRoleMapping{}).Error
}

// AuthMethodsByCspRoleIDs CSP Role 별 매핑의 인증 방식 (중복 제외)
func (r *CspMappingRepository) AuthMethodsByCspRoleIDs(cspRoleIDs []uint) (map[uint][]string, error) {
	methods := make(map[uint][]string, len(cspRoleIDs))
	if len(cspRoleIDs) == 0 {
		return methods, nil
	}
	var rows []struct {
		CspRoleID  uint
		AuthMethod string
	}
	if err := r.db.Model(&model.RoleMasterCspRoleMapping{}).
		Distinct("csp_role_id", "auth_method").
		Where("csp_role_id IN ?", cspRoleIDs).
		Order("csp_role_id, auth_method").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		methods[row.CspRoleID] = append(methods[row.CspRoleID], row.AuthMethod)
	}
	return methods, nil
}

// CountMappingsByCspRoleIDs CspRole 별로 매핑된 플랫폼 역할 수를 반환한다 (매핑 없는 ID 는 키 없음).
func (r *CspMappingRepository) CountMappingsByCspRoleIDs(cspRoleIDs []uint) (map[uint]int, error) {
	counts := make(map[uint]int, len(cspRoleIDs))
	if len(cspRoleIDs) == 0 {
		return counts, nil
	}
	var rows []struct {
		CspRoleID uint
		Cnt       int
	}
	if err := r.db.Model(&model.RoleMasterCspRoleMapping{}).
		Select("csp_role_id, COUNT(*) AS cnt").
		Where("csp_role_id IN ?", cspRoleIDs).
		Group("csp_role_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		counts[row.CspRoleID] = row.Cnt
	}
	return counts, nil
}
