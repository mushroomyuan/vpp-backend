package grpc

import (
	"context"
	"errors"

	resourcepb "github.com/mushroomyuan/vpp-backend/api/resource/proto/gen"
	"github.com/mushroomyuan/vpp-backend/resource/application/command"
)

// ImportAssets synchronously imports one batch in a single transaction.
// Validation failures return failed_items with an OK status (mirroring the
// application result contract); all other failures roll back completely.
func (s *Server) ImportAssets(ctx context.Context, req *resourcepb.ImportAssetsRequest) (*resourcepb.ImportResult, error) {
	logIn(ctx, "import_assets")

	items := make([]command.AssetImportItem, 0, len(req.GetItems()))
	for _, it := range req.GetItems() {
		items = append(items, AssetImportItemProtoToCommand(it))
	}
	result, err := s.importAssets.Handle(ctx, command.ImportAssets{
		TenantID:       req.GetTenantID(),
		SiteID:         req.GetSiteID(),
		IdempotencyKey: req.GetIdempotencyKey(),
		Items:          items,
	})
	return importResultToProto(result, err)
}

// ImportCUs synchronously imports one batch of CUs (same semantics as
// ImportAssets).
func (s *Server) ImportCUs(ctx context.Context, req *resourcepb.ImportCUsRequest) (*resourcepb.ImportResult, error) {
	logIn(ctx, "import_cus")

	items := make([]command.CUImportItem, 0, len(req.GetItems()))
	for _, it := range req.GetItems() {
		items = append(items, CUImportItemProtoToCommand(it))
	}
	result, err := s.importCUs.Handle(ctx, command.ImportCUs{
		TenantID:       req.GetTenantID(),
		AssetID:        req.GetAssetID(),
		IdempotencyKey: req.GetIdempotencyKey(),
		Items:          items,
	})
	return importResultToProto(result, err)
}

// ImportPoints synchronously imports one batch of points (same semantics as
// ImportAssets).
func (s *Server) ImportPoints(ctx context.Context, req *resourcepb.ImportPointsRequest) (*resourcepb.ImportResult, error) {
	logIn(ctx, "import_points")

	items := make([]command.PointImportItem, 0, len(req.GetItems()))
	for _, it := range req.GetItems() {
		items = append(items, PointImportItemProtoToCommand(it))
	}
	result, err := s.importPoints.Handle(ctx, command.ImportPoints{
		TenantID:       req.GetTenantID(),
		AssetID:        req.GetAssetID(),
		CUID:           req.GetCUID(),
		IdempotencyKey: req.GetIdempotencyKey(),
		Items:          items,
	})
	return importResultToProto(result, err)
}

// importResultToProto converts the application result contract shared by all
// three import RPCs: ErrImportValidation is not an RPC error — the aggregated
// failed_items ride back with an OK status.
func importResultToProto(result *command.ImportResult, err error) (*resourcepb.ImportResult, error) {
	if err != nil && !errors.Is(err, command.ErrImportValidation) {
		return nil, toGRPCError(err)
	}
	if result == nil {
		result = &command.ImportResult{}
	}
	resp := &resourcepb.ImportResult{
		CreatedIds:   result.CreatedIDs,
		SkippedCount: int64(result.SkippedCount),
	}
	for _, fe := range result.FailedItems {
		resp.FailedItems = append(resp.FailedItems, ImportItemErrorDomainToProto(fe))
	}
	return resp, nil
}
