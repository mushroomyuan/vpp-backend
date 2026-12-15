package postgres

import (
	"context"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/logging"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// NodeRepository wraps low-level GORM operations for the nodes table.
// It has no knowledge of domain types or domain errors; those concerns belong
// to the adapter layer.
type NodeRepository struct {
	pg *Postgres
}

func NewNodeRepository(pg *Postgres) *NodeRepository {
	return &NodeRepository{pg: pg}
}

// CreateNodeTx inserts a new node row and back-fills auto-generated columns
// via RETURNING *; pass a nil tx to run against the pool DB directly.
func (r *NodeRepository) CreateNodeTx(ctx context.Context, tx *gorm.DB, m *NodeModel) (err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.CreateNodeTx", m)
	defer func() { deferLog(m, &err) }()
	return r.pg.UseTransaction(tx).WithContext(ctx).Clauses(clause.Returning{}).Create(m).Error
}

// FindNodeByID returns the node matching tenantID + id.
// Returns gorm.ErrRecordNotFound when no row matches.
func (r *NodeRepository) FindNodeByID(ctx context.Context, tenantID, id string) (result *NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.FindNodeByID", id)
	defer func() { deferLog(result, &err) }()
	var m NodeModel
	err = r.pg.DB().WithContext(ctx).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		First(&m).Error
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// FindNodeByIDForUpdate is identical to FindNodeByID but acquires a FOR UPDATE
// row-level lock. Must be called inside a transaction (pass the *gorm.DB from
// the transaction callback).
func (r *NodeRepository) FindNodeByIDForUpdate(ctx context.Context, tx *gorm.DB, tenantID, id string) (result *NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.FindNodeByIDForUpdate", id)
	defer func() { deferLog(result, &err) }()
	var m NodeModel
	err = r.pg.UseTransaction(tx).WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		First(&m).Error
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// FindNodeByIDTx reads a node inside an existing transaction (no row lock).
// Use this for related rows while a transaction is already open.
func (r *NodeRepository) FindNodeByIDTx(ctx context.Context, tx *gorm.DB, tenantID, id string) (result *NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.FindNodeByIDTx", id)
	defer func() { deferLog(result, &err) }()
	var m NodeModel
	err = r.pg.UseTransaction(tx).WithContext(ctx).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		First(&m).Error
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ExistsNode returns true when a non-deleted node row exists for tenantID + id.
func (r *NodeRepository) ExistsNode(ctx context.Context, tenantID, id string) (exists bool, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.ExistsNode", id)
	defer func() { deferLog(exists, &err) }()
	var count int64
	err = r.pg.DB().WithContext(ctx).
		Model(&NodeModel{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		Count(&count).Error
	return count > 0, err
}

// UpdateNodeFields applies a partial update (map of column → value) to the
// node identified by tenantID + id.
// Returns gorm.ErrRecordNotFound when no row was modified.
func (r *NodeRepository) UpdateNodeFields(ctx context.Context, tenantID, id string, updates map[string]any) (err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.UpdateNodeFields", id)
	defer func() { deferLog(nil, &err) }()
	result := r.pg.DB().WithContext(ctx).
		Model(&NodeModel{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// UpdateNodeFieldsVersionTx applies a partial update inside tx and returns the
// node's version after the change. Callers that emit an outbox event in the same
// transaction use it to stamp the event with the version the change produced;
// reading the version before the update would race with concurrent writers.
func (r *NodeRepository) UpdateNodeFieldsVersionTx(ctx context.Context, tx *gorm.DB, tenantID, id string, updates map[string]any) (version int64, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.UpdateNodeFieldsVersionTx", id)
	defer func() { deferLog(version, &err) }()
	if err := r.UpdateNodeFieldsTx(ctx, tx, tenantID, id, updates); err != nil {
		return 0, err
	}
	if err := r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&NodeModel{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		Select("version").
		Scan(&version).Error; err != nil {
		return 0, err
	}
	return version, nil
}

// UpdateNodeFieldsTx is the transactional variant of UpdateNodeFields for use
// inside a transaction started by RunInTx.
func (r *NodeRepository) UpdateNodeFieldsTx(ctx context.Context, tx *gorm.DB, tenantID, id string, updates map[string]any) (err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.UpdateNodeFieldsTx", id)
	defer func() { deferLog(nil, &err) }()
	result := r.pg.UseTransaction(tx).WithContext(ctx).
		Model(&NodeModel{}).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// ListChildren returns direct children of parentID ordered by display_name.
// Pass an empty string for parentID to list root-level nodes (parent_id IS NULL).
func (r *NodeRepository) ListChildren(ctx context.Context, tenantID, parentID string) (results []*NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.ListChildren", parentID)
	defer func() { deferLog(results, &err) }()
	q := r.pg.DB().WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("display_name ASC")
	if strings.TrimSpace(parentID) == "" {
		q = q.Where("parent_id IS NULL")
	} else {
		q = q.Where("parent_id = ?", parentID)
	}
	err = q.Find(&results).Error
	return
}

// FindDescendants returns all non-deleted nodes whose path starts with
// pathPrefix+"/" (i.e. all proper descendants of a node), ordered by depth
// then path. The caller is responsible for computing pathPrefix (typically
// the node's own Path column value; fall back to the node's ID when Path is
// empty).
func (r *NodeRepository) FindDescendants(ctx context.Context, tenantID, pathPrefix string) (results []*NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.FindDescendants", pathPrefix)
	defer func() { deferLog(results, &err) }()
	err = r.pg.DB().WithContext(ctx).
		Where("tenant_id = ? AND path LIKE ?", tenantID, pathPrefix+"/%").
		Order("depth ASC").
		Order("path ASC").
		Find(&results).Error
	return
}

// FindDescendantsTx is the transactional variant of FindDescendants.
// excludeID may be passed to skip one specific node (typically the subtree root
// being moved, which is updated separately).
func (r *NodeRepository) FindDescendantsTx(ctx context.Context, tx *gorm.DB, tenantID, pathPrefix, excludeID string) (results []*NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.FindDescendantsTx", pathPrefix)
	defer func() { deferLog(results, &err) }()
	q := r.pg.UseTransaction(tx).WithContext(ctx).
		Where("tenant_id = ? AND path LIKE ?", tenantID, pathPrefix+"/%")
	if excludeID != "" {
		q = q.Where("id <> ?", excludeID)
	}
	err = q.Find(&results).Error
	return
}

// TenantIDByNodeID returns tenant_id for a node primary key (any type).
func (r *NodeRepository) TenantIDByNodeID(ctx context.Context, nodeID string) (tenantID string, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.TenantIDByNodeID", nodeID)
	defer func() { deferLog(tenantID, &err) }()
	err = r.pg.DB().WithContext(ctx).
		Model(&NodeModel{}).
		Select("tenant_id").
		Where("id = ?", nodeID).
		Limit(1).
		Scan(&tenantID).Error
	if err != nil {
		return "", err
	}
	if tenantID == "" {
		return "", gorm.ErrRecordNotFound
	}
	return tenantID, nil
}

// ListByIDs returns all non-deleted nodes matching ids within a tenant.
func (r *NodeRepository) ListByIDs(ctx context.Context, tenantID string, ids []string) (results []*NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.ListByIDs", ids)
	defer func() { deferLog(results, &err) }()
	if len(ids) == 0 {
		return nil, nil
	}
	err = r.pg.DB().WithContext(ctx).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Find(&results).Error
	return
}

// GetAncestorChain walks parent_id links from id up to the root and returns
// the chain in root-first order (i.e. root at index 0, id at the last index).
// Note: this issues one SQL round-trip per level; use only for shallow trees
// or breadcrumb rendering.
func (r *NodeRepository) GetAncestorChain(ctx context.Context, tenantID, id string) (results []*NodeModel, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.GetAncestorChain", id)
	defer func() { deferLog(results, &err) }()
	var chain []*NodeModel
	curID := id
	for i := 0; i < 1024; i++ {
		var row NodeModel
		if err = r.pg.DB().WithContext(ctx).
			Where("id = ? AND tenant_id = ?", curID, tenantID).
			First(&row).Error; err != nil {
			return nil, err
		}
		chain = append(chain, &row)
		if row.ParentID == nil || strings.TrimSpace(*row.ParentID) == "" {
			break
		}
		curID = strings.TrimSpace(*row.ParentID)
	}
	// reverse to root-first order
	for l, rIdx := 0, len(chain)-1; l < rIdx; l, rIdx = l+1, rIdx-1 {
		chain[l], chain[rIdx] = chain[rIdx], chain[l]
	}
	return chain, nil
}

// SoftDeleteNode sets deleted_at on the single node identified by tenantID + id
// and returns the node's version after the delete. Returns
// gorm.ErrRecordNotFound when no row was deleted.
func (r *NodeRepository) SoftDeleteNode(ctx context.Context, tenantID, id string) (version int64, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.SoftDeleteNode", id)
	defer func() { deferLog(version, &err) }()
	return r.SoftDeleteNodeTx(ctx, nil, tenantID, id)
}

// SoftDeleteNodeTx is the transactional variant of SoftDeleteNode; pass a nil
// tx to run against the pool DB directly.
//
// The delete bumps version like every other mutation: the delete event must
// carry a version strictly greater than the previous change, otherwise a
// consumer that already applied that change would reject the delete as stale.
func (r *NodeRepository) SoftDeleteNodeTx(ctx context.Context, tx *gorm.DB, tenantID, id string) (version int64, err error) {
	var row struct{ Version int64 }
	result := r.pg.UseTransaction(tx).WithContext(ctx).Raw(`
		UPDATE nodes
		SET    deleted_at = NOW(), updated_at = NOW(), version = version + 1
		WHERE  id = ? AND tenant_id = ? AND deleted_at IS NULL
		RETURNING version
	`, id, tenantID).Scan(&row)
	if result.Error != nil {
		return 0, result.Error
	}
	if result.RowsAffected == 0 {
		return 0, gorm.ErrRecordNotFound
	}
	return row.Version, nil
}

// SoftDeleteSubtree soft-deletes the root node (matched by id) and all
// descendants (matched by pathPrefix+"/%") and returns the root's version after
// the delete.
func (r *NodeRepository) SoftDeleteSubtree(ctx context.Context, tenantID, id, pathPrefix string) (version int64, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.SoftDeleteSubtree", id)
	defer func() { deferLog(version, &err) }()
	return r.SoftDeleteSubtreeTx(ctx, nil, tenantID, id, pathPrefix)
}

// SoftDeleteSubtreeTx is the transactional variant of SoftDeleteSubtree; pass
// a nil tx to run against the pool DB directly.
func (r *NodeRepository) SoftDeleteSubtreeTx(ctx context.Context, tx *gorm.DB, tenantID, id, pathPrefix string) (version int64, err error) {
	type deletedNode struct {
		ID      string
		Version int64
	}
	var rows []deletedNode
	result := r.pg.UseTransaction(tx).WithContext(ctx).Raw(`
		UPDATE nodes
		SET    deleted_at = NOW(), updated_at = NOW(), version = version + 1
		WHERE  tenant_id = ? AND (id = ? OR path LIKE ?) AND deleted_at IS NULL
		RETURNING id, version
	`, tenantID, id, pathPrefix+"/%").Scan(&rows)
	if result.Error != nil {
		return 0, result.Error
	}
	for _, row := range rows {
		if row.ID == id {
			return row.Version, nil
		}
	}
	return 0, gorm.ErrRecordNotFound
}

// FindExistingNodeIDsTx returns the subset of ids that already exist for the
// tenant, including soft-deleted rows (their PKs are still occupied). Used by
// idempotent batch import to skip replayed rows.
func (r *NodeRepository) FindExistingNodeIDsTx(ctx context.Context, tx *gorm.DB, tenantID string, ids []string) (result []string, err error) {
	_, deferLog := logging.WhenDB(ctx, "NodeRepository.FindExistingNodeIDsTx", ids)
	defer func() { deferLog(nil, &err) }()
	err = r.pg.UseTransaction(tx).WithContext(ctx).Unscoped().Model(&NodeModel{}).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Pluck("id", &result).Error
	return
}

// RunInTx starts a database transaction and passes the *gorm.DB handle to f.
// The transaction is committed on nil return and rolled back on any error.
func (r *NodeRepository) RunInTx(f func(tx *gorm.DB) error) error {
	return r.pg.StartTransaction(f)
}
