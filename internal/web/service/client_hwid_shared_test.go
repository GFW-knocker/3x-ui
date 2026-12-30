package service

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/GFW-knocker/3x-ui/v3/internal/database"
	"github.com/GFW-knocker/3x-ui/v3/internal/database/model"
	"github.com/GFW-knocker/3x-ui/v3/internal/xray"
)

// Single final delete must preserve shared-subscription HWIDs
// while any normalized owner survives, and clean them once the final owner is deleted (#7660).
func TestClientDelete_SharedSubIDPreservesSurvivingHWIDs(t *testing.T) {
	const subID = "shared-sub-7660"
	modes := []struct {
		name           string
		survivorSubID  string
		exactKeyLimit1 bool
	}{
		{"exact_subId", subID, true},
		{"whitespace_legacy_subId", "  " + subID + " \t", false},
	}
	for _, keepTraffic := range []bool{false, true} {
		for _, mode := range modes {
			t.Run(fmt.Sprintf("keepTraffic=%t/%s", keepTraffic, mode.name), func(t *testing.T) {
				initClientHwidTestDB(t)
				db := database.GetDB()
				svc := &ClientService{}
				inboundSvc := &InboundService{}

				ownerA := &model.ClientRecord{
					Email:     "owner-a@shared",
					SubID:     subID,
					UUID:      "11111111-2222-4333-8444-555555555601",
					Enable:    true,
					LimitHwid: 2,
				}
				ownerB := &model.ClientRecord{
					Email:     "owner-b@shared",
					SubID:     mode.survivorSubID,
					UUID:      "11111111-2222-4333-8444-555555555602",
					Enable:    true,
					LimitHwid: 1,
				}
				if err := db.Create(ownerA).Error; err != nil {
					t.Fatalf("seed ownerA: %v", err)
				}
				if err := db.Create(ownerB).Error; err != nil {
					t.Fatalf("seed ownerB: %v", err)
				}
				// ClientRecord.Enable has default:true; persist disabled explicitly via UpdateColumn.
				if err := db.Model(&model.ClientRecord{}).Where("id = ?", ownerB.Id).UpdateColumn("enable", false).Error; err != nil {
					t.Fatalf("disable ownerB: %v", err)
				}
				var reloadedB model.ClientRecord
				if err := db.First(&reloadedB, ownerB.Id).Error; err != nil {
					t.Fatalf("reload ownerB: %v", err)
				}
				if reloadedB.Enable || reloadedB.SubID != mode.survivorSubID {
					t.Fatalf("persisted ownerB = {Enable:%t SubID:%q}, want {false %q}", reloadedB.Enable, reloadedB.SubID, mode.survivorSubID)
				}
				var attachCount int64
				if err := db.Model(&model.ClientInbound{}).Where("client_id = ?", ownerB.Id).Count(&attachCount).Error; err != nil || attachCount != 0 {
					t.Fatalf("ownerB attachments = %d (%v), want 0", attachCount, err)
				}

				if r, err := svc.EnforceHwidForSubID(subID, HwidRequest{Hwid: "dev-first"}); err != nil || !r.Allowed {
					t.Fatalf("register first: %+v, %v", r, err)
				}
				if r, err := svc.EnforceHwidForSubID(subID, HwidRequest{Hwid: "dev-second"}); err != nil || !r.Allowed {
					t.Fatalf("register second: %+v, %v", r, err)
				}
				var initialRows []model.ClientHwid
				if err := db.Where("sub_id = ?", subID).Order("id").Find(&initialRows).Error; err != nil || len(initialRows) != 2 {
					t.Fatalf("initial hwids: %+v, %v", initialRows, err)
				}
				var firstID, secondID int
				for _, row := range initialRows {
					if row.HwidHash == hashHwid("dev-second") {
						secondID = row.Id
					} else {
						firstID = row.Id
					}
				}

				if _, err := svc.Delete(inboundSvc, ownerA.Id, keepTraffic); err != nil {
					t.Fatalf("Delete(ownerA): %v", err)
				}

				if err := db.First(&reloadedB, ownerB.Id).Error; err != nil || reloadedB.Enable || reloadedB.SubID != mode.survivorSubID {
					t.Fatalf("surviving ownerB after delete = {Enable:%t SubID:%q} (%v), want disabled %q", reloadedB.Enable, reloadedB.SubID, err, mode.survivorSubID)
				}
				var surviving []model.ClientHwid
				if err := db.Where("sub_id = ?", subID).Order("id").Find(&surviving).Error; err != nil {
					t.Fatalf("load surviving hwids: %v", err)
				}
				if len(surviving) != 2 {
					t.Fatalf("surviving hwids after deleting one co-owner = %d, want 2 (%+v)", len(surviving), surviving)
				}
				if surviving[0].Id != firstID || surviving[1].Id != secondID {
					t.Fatalf("surviving hwids = %+v, want rows %d and %d", surviving, firstID, secondID)
				}
				if mode.exactKeyLimit1 {
					if r, err := svc.EnforceHwidForSubID(subID, HwidRequest{Hwid: "dev-first"}); err != nil || !r.Allowed || !r.Active || r.Limit != 1 {
						t.Fatalf("gate for a registered device under survivor limit=1 = %+v, %v", r, err)
					}
					if r, err := svc.EnforceHwidForSubID(subID, HwidRequest{Hwid: "dev-third"}); err != nil || r.Allowed || !r.MaxDevicesReached || r.Limit != 1 {
						t.Fatalf("gate for third device under survivor limit=1 = %+v, %v", r, err)
					}
					var afterThird int64
					if err := db.Model(&model.ClientHwid{}).Where("sub_id = ?", subID).Count(&afterThird).Error; err != nil || afterThird != 2 {
						t.Fatalf("hwid count after denied third device = %d (%v), want 2", afterThird, err)
					}
				}

				// Deleting the final normalized owner must remove both original HWID rows.
				if _, err := svc.Delete(inboundSvc, ownerB.Id, keepTraffic); err != nil {
					t.Fatalf("Delete(ownerB): %v", err)
				}
				var remaining int64
				if err := db.Model(&model.ClientHwid{}).Where("sub_id = ?", subID).Count(&remaining).Error; err != nil {
					t.Fatalf("count remaining hwids: %v", err)
				}
				if remaining != 0 {
					t.Fatalf("remaining hwids after deleting final owner = %d, want 0", remaining)
				}
			})
		}
	}
}

// Single delete must evaluate the verified record's current SubID at finalization
// and roll back the final transaction if HWID deletion fails (#7660).
func TestClientDelete_SubIDPreFinalizationChangeAndRollback(t *testing.T) {
	t.Run("subID changed before finalization", func(t *testing.T) {
		initClientHwidTestDB(t)
		db := database.GetDB()
		svc := &ClientService{}
		inboundSvc := &InboundService{}

		const (
			oldSharedSub = "sub-old-shared"
			newUniqueSub = "sub-new-unique"
		)
		const email = "moving-sub@example.com"
		ib := &model.Inbound{
			UserId:   1,
			Tag:      "hwid-sub-change",
			Enable:   true,
			Port:     45201,
			Protocol: model.VLESS,
			Settings: fmt.Sprintf(`{"clients": [{"id": "11111111-2222-4333-8444-555555555701", "email": %q, "subId": %q, "enable": true}]}`, email, oldSharedSub),
		}
		if err := db.Create(ib).Error; err != nil {
			t.Fatalf("seed inbound: %v", err)
		}
		target := &model.ClientRecord{
			Email: email, SubID: oldSharedSub, UUID: "11111111-2222-4333-8444-555555555701", Enable: true,
		}
		survivor := &model.ClientRecord{
			Email: "stay-old@example.com", SubID: oldSharedSub, UUID: "11111111-2222-4333-8444-555555555702", Enable: true,
		}
		if err := db.Create(target).Error; err != nil {
			t.Fatalf("seed target: %v", err)
		}
		if err := db.Create(survivor).Error; err != nil {
			t.Fatalf("seed survivor: %v", err)
		}
		if err := db.Create(&model.ClientInbound{ClientId: target.Id, InboundId: ib.Id}).Error; err != nil {
			t.Fatalf("link target: %v", err)
		}
		for _, row := range []*model.ClientHwid{
			{SubID: oldSharedSub, HwidHash: hashHwid("dev-old-shared")},
			{SubID: newUniqueSub, HwidHash: hashHwid("dev-new-unique")},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("seed hwid %s: %v", row.SubID, err)
			}
		}

		// Mutate clients.sub_id during inbound fan-out before deleteClient's final transaction runs.
		const cbName = "test:mutate_subid_before_final_delete"
		var mutated atomic.Bool
		if err := db.Callback().Update().After("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "inbounds" || !mutated.CompareAndSwap(false, true) {
				return
			}
			_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).
				Model(&model.ClientRecord{}).Where("id = ?", target.Id).Update("sub_id", " "+newUniqueSub+" ").Error)
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Callback().Update().Remove(cbName) })

		if _, err := svc.Delete(inboundSvc, target.Id, false); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if !mutated.Load() {
			t.Fatal("pre-finalization sub_id mutation callback did not fire")
		}
		var oldCount, newCount int64
		if err := db.Model(&model.ClientHwid{}).Where("sub_id = ?", oldSharedSub).Count(&oldCount).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.ClientHwid{}).Where("sub_id = ?", newUniqueSub).Count(&newCount).Error; err != nil {
			t.Fatal(err)
		}
		if oldCount != 1 {
			t.Fatalf("oldSharedSub hwid count = %d, want 1 (still owned by survivor)", oldCount)
		}
		if newCount != 0 {
			t.Fatalf("newUniqueSub hwid count = %d, want 0 (current SubID at finalization was unowned)", newCount)
		}
	})

	t.Run("hwid delete error after parent delete rolls back final tx", func(t *testing.T) {
		initClientHwidTestDB(t)
		db := database.GetDB()
		svc := &ClientService{}
		inboundSvc := &InboundService{}

		rec := &model.ClientRecord{
			Email: "rollback-hwid@example.com", SubID: "sub-rollback-hwid",
			UUID: "11111111-2222-4333-8444-555555555703", Enable: true,
		}
		if err := db.Create(rec).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.ClientHwid{SubID: rec.SubID, HwidHash: hashHwid("dev-rb")}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&xray.ClientTraffic{InboundId: 1, Email: rec.Email, Enable: true, Up: 42}).Error; err != nil {
			t.Fatal(err)
		}

		const cbName = "test:fail_hwid_delete_after_parent"
		var sawParentDeleted atomic.Bool
		if err := db.Callback().Delete().Before("gorm:delete").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "client_hwids" {
				return
			}
			var parentCount int64
			if err := tx.Session(&gorm.Session{NewDB: true}).Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Count(&parentCount).Error; err != nil {
				_ = tx.AddError(err)
				return
			}
			if parentCount == 0 {
				sawParentDeleted.Store(true)
			}
			_ = tx.AddError(errors.New("injected hwid delete failure"))
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Callback().Delete().Remove(cbName) })

		if _, err := svc.Delete(inboundSvc, rec.Id, false); err == nil {
			t.Fatal("expected injected HWID delete failure")
		}
		_ = db.Callback().Delete().Remove(cbName)
		if !sawParentDeleted.Load() {
			t.Fatal("HWID cleanup ran before parent ClientRecord was deleted in the same transaction")
		}

		var recCount, hwidCount, trafficCount int64
		if err := db.Model(&model.ClientRecord{}).Where("id = ?", rec.Id).Count(&recCount).Error; err != nil || recCount != 1 {
			t.Fatalf("client record count after rollback = %d (%v), want 1", recCount, err)
		}
		if err := db.Model(&model.ClientHwid{}).Where("sub_id = ?", rec.SubID).Count(&hwidCount).Error; err != nil || hwidCount != 1 {
			t.Fatalf("hwid count after rollback = %d (%v), want 1", hwidCount, err)
		}
		if err := db.Model(&xray.ClientTraffic{}).Where("email = ?", rec.Email).Count(&trafficCount).Error; err != nil || trafficCount != 1 {
			t.Fatalf("traffic count after rollback = %d (%v), want 1", trafficCount, err)
		}
	})
}
