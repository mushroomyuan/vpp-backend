package command

import (
	"strings"
	"testing"

	"github.com/mushroomyuan/vpp-backend/api/contracts"
	"github.com/mushroomyuan/vpp-backend/resource/domain/model"
)

func TestAssetImportItem_Validate(t *testing.T) {
	t.Parallel()

	ok := AssetImportItem{Name: "bess"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (AssetImportItem{}).Validate(); err == nil || !strings.Contains(err.Error(), "Name") {
		t.Fatalf("empty name: %v", err)
	}

	empty := ""
	neg := -1.0
	cases := []AssetImportItem{
		{Name: "x", SubType: &empty},
		{Name: "x", DispatchMode: &empty},
		{Name: "x", EnergyType: &empty},
		{Name: "x", OwnerType: &empty},
		{Name: "x", Description: &empty},
		{Name: "x", RatedCapacityKW: &neg},
	}
	for i, item := range cases {
		if err := item.Validate(); err == nil {
			t.Fatalf("case %d: want error", i)
		}
	}
}

func TestCUImportItem_Validate(t *testing.T) {
	t.Parallel()

	if err := (CUImportItem{Name: "cu", Type: "modbus"}).Validate(); err != nil {
		t.Fatal(err)
	}
	err := (CUImportItem{}).Validate()
	if err == nil || !strings.Contains(err.Error(), "Name") || !strings.Contains(err.Error(), "Type") {
		t.Fatalf("want both missing fields: %v", err)
	}
}

func TestPointImportItem_Validate(t *testing.T) {
	t.Parallel()

	if err := (PointImportItem{
		MetricID:        string(contracts.MetricEnergyStorageStateOfCharge),
		ExternalAddress: "soc", AccessMode: model.AccessModeRead, Scale: 1,
	}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (PointImportItem{
		ExternalAddress: "soc", AccessMode: model.AccessModeRead, Scale: 1,
	}).Validate(); err == nil {
		t.Fatal("missing MetricID")
	}
	if err := (PointImportItem{
		MetricID: "soc", ExternalAddress: "soc", AccessMode: model.AccessModeRead, Scale: 1,
	}).Validate(); err == nil {
		t.Fatal("invalid MetricID")
	}
}
