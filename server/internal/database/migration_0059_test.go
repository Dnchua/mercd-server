package database

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// TestResourceDropsAndSPBoost0059 验证 0059 迁移：
//   - 金币本（gold_1..4）掉落量 ×3（1500/6000/18000/45000）；
//   - 素材本（mat_*_1..4）掉落期望上调至 2.5–2.8 倍；
//   - 资源副本草稿 initial_power 全部 >= 25000；
//   - 重复迁移幂等。
func TestResourceDropsAndSPBoost0059(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	src, _ := fs.Sub(migrations, "migrations")
	names, err := EmbeddedMigrationNames()
	if err != nil {
		t.Fatal(err)
	}
	has0059 := false
	pre := fstest.MapFS{}
	for _, n := range names {
		if strings.HasPrefix(n, "0059_") {
			has0059 = true
			break
		}
		raw, rerr := fs.ReadFile(src, n)
		if rerr != nil {
			t.Fatal(rerr)
		}
		pre[n] = &fstest.MapFile{Data: raw}
	}
	if !has0059 {
		t.Fatalf("未找到 0059_ 迁移: %v", names)
	}
	if err = migrate(ctx, db, pre); err != nil {
		t.Fatal(err)
	}

	// 升级前核对旧基线值。
	var minC, maxC int
	if err = db.QueryRow(`SELECT min_count,max_count FROM cn35_resource_quest_drops WHERE quest_key='gold_4' AND seq=1`).Scan(&minC, &maxC); err != nil || minC != 15000 || maxC != 15000 {
		t.Fatalf("升级前 gold_4 = %d..%d err=%v, want 15000..15000", minC, maxC, err)
	}

	if err = Migrate(ctx, db); err != nil {
		t.Fatalf("0059 迁移失败: %v", err)
	}

	// 校验金币本 4 档 ×3。
	wantGold := map[string]int{"gold_1": 1500, "gold_2": 6000, "gold_3": 18000, "gold_4": 45000}
	for qk, want := range wantGold {
		if err = db.QueryRow(`SELECT min_count,max_count FROM cn35_resource_quest_drops WHERE quest_key=? AND seq=1`, qk).Scan(&minC, &maxC); err != nil || minC != want || maxC != want {
			t.Fatalf("%s = %d..%d err=%v, want %d", qk, minC, maxC, err, want)
		}
	}
	// 校验素材本代表档位（初级/中级/上级/特级）。
	type dropCheck struct {
		qk     string
		seq    int
		chance int
		minC   int
		maxC   int
	}
	checks := []dropCheck{
		{"mat_fire_1", 1, 10000, 5, 8},
		{"mat_fire_1", 2, 6500, 1, 1},
		{"mat_aqua_2", 1, 10000, 8, 10},
		{"mat_aqua_2", 2, 10000, 2, 3},
		{"mat_aqua_2", 3, 2500, 1, 1},
		{"mat_wind_3", 1, 10000, 10, 15},
		{"mat_wind_3", 2, 10000, 5, 8},
		{"mat_wind_3", 3, 10000, 1, 1},
		{"mat_dark_4", 1, 10000, 15, 20},
		{"mat_dark_4", 2, 10000, 8, 10},
		{"mat_dark_4", 3, 10000, 3, 5},
	}
	for _, c := range checks {
		var bp int
		if err = db.QueryRow(`SELECT chance_bp,min_count,max_count FROM cn35_resource_quest_drops WHERE quest_key=? AND seq=?`, c.qk, c.seq).Scan(&bp, &minC, &maxC); err != nil {
			t.Fatalf("%s seq=%d: %v", c.qk, c.seq, err)
		}
		if bp != c.chance || minC != c.minC || maxC != c.maxC {
			t.Fatalf("%s seq=%d = (%d,%d..%d), want (%d,%d..%d)", c.qk, c.seq, bp, minC, maxC, c.chance, c.minC, c.maxC)
		}
	}
	// 校验全部资源副本草稿 initial_power >= 25000。
	var lowSP int
	if err = db.QueryRow(`SELECT count(*) FROM cn35_resource_quest_drafts WHERE initial_power < 25000`).Scan(&lowSP); err != nil || lowSP != 0 {
		t.Fatalf("仍有 initial_power < 25000 的资源副本草稿: %d err=%v", lowSP, err)
	}
	if err = Migrate(ctx, db); err != nil {
		t.Fatalf("重复迁移应幂等: %v", err)
	}
}
