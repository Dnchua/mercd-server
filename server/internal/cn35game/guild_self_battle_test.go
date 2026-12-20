package cn35game_test

import (
	"database/sql"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/Dnchua/mercd-server/server/internal/cardcatalog"
	"github.com/Dnchua/mercd-server/server/internal/cn35game"
	"github.com/Dnchua/mercd-server/server/internal/cn35store"
	"github.com/Dnchua/mercd-server/server/internal/httpapi"
)

func newSelfBattleEnv(t *testing.T) (*httptest.Server, *cn35store.Store, string, string, string, string) {
	t.Helper()
	cat, err := cardcatalog.Load(filepath.Join("..", "..", "assets", "shared", "cards"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := cn35store.Open(filepath.Join(t.TempDir(), "gw-self.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err = st.ConfigureGuildSolo(cn35store.DefaultGuildSoloSettings); err != nil {
		t.Fatal(err)
	}
	// 故意选非会战开放时段（凌晨 03:00），验证训练机不受会战窗口限制。
	now := time.Date(2026, 12, 7, 3, 0, 0, 0, time.FixedZone("Asia/Shanghai", 8*3600))
	st.SetClock(func() time.Time { return now })
	reg := httpapi.NewRegistry()
	cn35game.Register(reg, cn35game.Deps{
		Accounts: st, Sessions: st, Inventory: st, Decks: st, Quests: st,
		Battles: st, Guild: st, Catalog: cat,
		AssetsDir:  filepath.Join("..", "..", "assets", "cn350"),
		ServerHost: "127.0.0.1:18093",
		GuildClock: func() time.Time { return now },
	})
	for _, p := range []string{"/guilds/guild_quest_execute.json", "/guilds/self_battle_start", "/guilds/self_battle_result"} {
		if _, ok := reg.Lookup("POST", p); !ok {
			t.Fatalf("演习路由未注册 POST: %s", p)
		}
	}
	srv, err := httpapi.NewServer(httpapi.Options{Addr: "127.0.0.1:0"}, reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	uid, sk, s0, s1 := establishSession(t, ts.URL, "gw-self-battle")
	seedBattleUnits(t, st, uid)
	return ts, st, uid, sk, s0, s1
}

// TestGuildSelfBattleFullDeckAndBuffs 验证：
//  1. preset_data 下发 consts.guild_battle_self_simulate=true；
//  2. 单人游玩时 /guilds/monsters 返回玩家全量魔宠（不限 2 只），可满编 5 槽防卫并保留真实体型与 [1.0..1.8] 槽位倍率；
//  3. /guilds/guild_quest_execute.json?mode=self_battle&h=&p= 非会战时段可零 BP 开启；
//     h 仅增加我方 initial_power，p(%) 仅强化敌方 boss_appear_table 的 powerup_rate，不改变我方单位面板；
//  4. ap_use_url 与 result_url 零 BP/GP 副作用且 next_page_message 回 GuildDeck（无 method=Stack）。
func TestGuildSelfBattleFullDeckAndBuffs(t *testing.T) {
	ts, st, uid, sk, s0, s1 := newSelfBattleEnv(t)

	// 1. 开关检查：preset_data.data.consts.guild_battle_self_simulate == true。
	preset := gameJSON(t, ts.URL, "/users/preset_data.json", uid, sk, s0, s1, "", "_method=GET")
	consts := preset["data"].(map[string]any)["consts"].(map[string]any)
	if v, ok := consts["guild_battle_self_simulate"].(bool); !ok || !v {
		t.Fatalf("consts.guild_battle_self_simulate = %#v, want true", consts["guild_battle_self_simulate"])
	}

	// 2. 自建单人公会，插入 6 只魔宠（含高体型与缺纪念版基础面板的融合宠 100011），验证单人不限 2 只。
	g, err := st.CreateGuild(uid, "演习测试会", "2", "1", "", "create-self")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.DB().Exec(`UPDATE cn35_player_profiles SET bp=300 WHERE user_id=?`, uid); err != nil {
		t.Fatal(err)
	}
	monSpecs := []struct {
		uuid  string
		id    int
		scale string
	}{
		{"m-0", 179, "1.750"},
		{"m-1", 355, "1.620"},
		{"m-2", 81, "1.340"},
		{"m-3", 95, "1.480"},
		{"m-4", 100011, "1.950"}, // 融合 4★ 魔宠（测试兜底面板与真实体型）
		{"m-5", 1, "1.200"},
	}
	if err = st.WithTx(func(tx *sql.Tx) error {
		for _, sp := range monSpecs {
			if err := cn35store.InsertMonsterTx(tx, uid, cn35game.MonsterRecord{
				UUID: sp.uuid, MonsterID: sp.id, Level: 1,
				Scale: strPtr(sp.scale), RealScale: strPtr(sp.scale),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 空防卫开演习应回友好业务 modal（不 500、不黑屏）。
	emptyResp := gameJSON(t, ts.URL, "/guilds/guild_quest_execute.json", uid, sk, s0, s1,
		"mode=self_battle&guild_id="+url.QueryEscape(g.ID)+"&difficulty_id=very_hard&h=50000&p=1000&party_id=001", "_method=GET")
	if _, ok := emptyResp["modal"].(map[string]any); !ok {
		t.Fatalf("无防卫魔宠开演习应回 modal，got: %#v", emptyResp)
	}

	// 备选池应含玩家全量魔宠（≥6 只，而非 2 只上限）。
	monResp := gameJSON(t, ts.URL, "/guilds/monsters", uid, sk, s0, s1, "", "_method=GET")
	monData := monResp["data"].(map[string]any)
	gmList := monData["guild_monsters"].([]any)
	if len(gmList) < 6 {
		t.Fatalf("单人 /guilds/monsters 备选魔宠仅 %d 只，应包含全部 6 只", len(gmList))
	}
	// 满编 5 槽防卫卡组。
	for i := 0; i < 5; i++ {
		setResp := gameJSON(t, ts.URL, "/guilds/set_deck", uid, sk, s0, s1,
			fmt.Sprintf("party_index=%d&uuid=%s", i, monSpecs[i].uuid), "_method=GET")
		if setResp["modal"] != nil {
			t.Fatalf("set_deck slot %d 失败: %v", i, setResp["modal"])
		}
	}
	// 校验 /guilds/deck 返回 5 槽真实体型与 [1, 1.2, 1.4, 1.6, 1.8] 倍率。
	deckResp := gameJSON(t, ts.URL, "/guilds/deck", uid, sk, s0, s1, "", "_method=GET")
	deckData := deckResp["data"].(map[string]any)
	gd := deckData["guild_deck"].(map[string]any)
	if len(gd) != 5 {
		t.Fatalf("guild_deck 槽位数 = %d, want 5", len(gd))
	}
	slot0 := gd["0"].(map[string]any)
	if math.Abs(slot0["scale"].(float64)-1.75) > 1e-6 {
		t.Fatalf("slot 0 真实体型丢失: scale=%v want 1.75", slot0["scale"])
	}
	rates := deckData["guild_deck_data"].(map[string]any)["powerup_rate"].([]any)
	wantRates := []float64{1.0, 1.2, 1.4, 1.6, 1.8}
	for i, wr := range wantRates {
		if math.Abs(rates[i].(float64)-wr) > 1e-6 {
			t.Fatalf("guild_deck_data.powerup_rate[%d] = %v, want %v", i, rates[i], wr)
		}
	}

	// 3. 分别以 (h=0, p=0) 与 (h=50000, p=1000) 启动演习，交叉验证：
	//    - h 只加给我方 initial_power；
	//    - p 只加给敌方防卫魔宠 boss_appear_table，我方 units 面板不变！
	docBase := gameJSON(t, ts.URL, "/guilds/guild_quest_execute.json", uid, sk, s0, s1,
		"mode=self_battle&guild_id="+url.QueryEscape(g.ID)+"&difficulty_id=very_hard&h=0&p=0&party_id=001", "_method=GET")
	docBuff := gameJSON(t, ts.URL, "/guilds/guild_quest_execute.json", uid, sk, s0, s1,
		"mode=self_battle&guild_id="+url.QueryEscape(g.ID)+"&difficulty_id=very_hard&h=50000&p=1000&party_id=001", "_method=GET")

	qBase := docBase["quest"].(map[string]any)
	qBuff := docBuff["quest"].(map[string]any)
	if qBuff["mode"] != "self_battle" {
		t.Fatalf("quest.mode = %v, want self_battle", qBuff["mode"])
	}
	if qBuff["continuable"] != true {
		t.Fatalf("quest.continuable = %v, want true（演习无钻续关）", qBuff["continuable"])
	}
	if qBuff["use_ap"].(float64) != 0 {
		t.Fatalf("quest.use_ap = %v, want 0", qBuff["use_ap"])
	}
	if _, hasLose := docBuff["lose_url"]; hasLose {
		t.Fatalf("演习不应下发 lose_url，got %v", docBuff["lose_url"])
	}
	if docBuff["next_page_message"] != "name=GuildDeck&base=Common/Pages/GuildDeck" {
		t.Fatalf("next_page_message = %v", docBuff["next_page_message"])
	}
	spDiff := qBuff["initial_power"].(float64) - qBase["initial_power"].(float64)
	if spDiff != 50000 {
		t.Fatalf("应援 SP 未生效: base=%v buff=%v diff=%v want 50000", qBase["initial_power"], qBuff["initial_power"], spDiff)
	}

	// 我方同伴单位在 p=0 与 p=1000 下 HP/AT 必须完全相同（祈祷只加给敌方）。
	uBase := docBase["units"].([]any)[0].(map[string]any)
	uBuff := docBuff["units"].([]any)[0].(map[string]any)
	if uBase["hp"] != uBuff["hp"] || uBase["at"] != uBuff["at"] {
		t.Fatalf("祈祷误加到了我方单位: base=(%v,%v) buff=(%v,%v)", uBase["hp"], uBase["at"], uBuff["hp"], uBuff["at"])
	}

	// 敌方 5 只防卫魔宠按槽位 0..4 出场，每波 1 只（interval_sec=40），
	// powerup_rate = scale * slotRate * (1 + p/100)。
	bossBase := docBase["boss_appear_table"].(map[string]any)["1"].([]any)
	bossBuff := docBuff["boss_appear_table"].(map[string]any)["1"].([]any)
	if len(bossBase) != 5 || len(bossBuff) != 5 {
		t.Fatalf("boss 数 = %d / %d, want 5", len(bossBase), len(bossBuff))
	}
	wantScales := []float64{1.75, 1.62, 1.34, 1.48, 1.95}
	for i := 0; i < 5; i++ {
		bb0 := bossBase[i].(map[string]any)
		bb1 := bossBuff[i].(map[string]any)
		if bb1["interval_sec"].(float64) != 40 {
			t.Fatalf("slot %d interval_sec = %v, want 40", i, bb1["interval_sec"])
		}
		wantP0 := math.Round(wantScales[i]*wantRates[i]*1.0*10000) / 10000
		wantP1 := math.Round(wantScales[i]*wantRates[i]*11.0*10000) / 10000
		if math.Abs(bb0["powerup_rate"].(float64)-wantP0) > 1e-4 {
			t.Fatalf("slot %d p=0 powerup_rate = %v, want %v", i, bb0["powerup_rate"], wantP0)
		}
		if math.Abs(bb1["powerup_rate"].(float64)-wantP1) > 1e-4 {
			t.Fatalf("slot %d p=1000 powerup_rate = %v, want %v", i, bb1["powerup_rate"], wantP1)
		}
	}

	// 融合宠 100011 必须有正值 hp/at（不会 0 血秒死）。
	m100011 := docBuff["monsters"].(map[string]any)["100011"].(map[string]any)
	if m100011["hp"].(float64) <= 0 || m100011["at"].(float64) <= 0 {
		t.Fatalf("融合宠 100011 缺面板兜底: hp=%v at=%v", m100011["hp"], m100011["at"])
	}

	// asset_names 严禁重复键（客户端 textures.Add 重复即崩）。
	seenAssets := map[string]bool{}
	for _, a := range docBuff["asset_names"].([]any) {
		s := a.(string)
		if seenAssets[s] {
			t.Fatalf("asset_names 存在重复资源: %s", s)
		}
		seenAssets[s] = true
	}

	// 4. 走完 ap_use_url 与 result_url：零 BP 扣减、零 GP 污染、无真实会战出击行。
	for _, key := range []string{"ap_use_url", "result_url"} {
		raw := docBuff[key].(string)
		u, err := url.Parse(raw)
		if err != nil || u.RawQuery == "" {
			t.Fatalf("%s 非法或无 query: %q", key, raw)
		}
		q := u.RawQuery + "&time=12.5&mc=0"
		resp := gameJSON(t, ts.URL, u.Path, uid, sk, s0, s1, q, "_method=GET")
		if resp["status"] != "success" {
			t.Fatalf("%s 应回 success, got %v", key, resp)
		}
		if key == "result_url" && resp["total_gp"].(float64) != 0 {
			t.Fatalf("演习结算不应给 GP: %v", resp["total_gp"])
		}
	}
	var bp, atkCount int
	if err := st.DB().QueryRow(`SELECT bp FROM cn35_player_profiles WHERE user_id=?`, uid).Scan(&bp); err != nil || bp != 300 {
		t.Fatalf("演习不应扣 BP: bp=%d err=%v", bp, err)
	}
	if err := st.DB().QueryRow(`SELECT count(*) FROM cn35_gw_attacks WHERE user_id=?`, uid).Scan(&atkCount); err != nil || atkCount != 0 {
		t.Fatalf("演习不应写 cn35_gw_attacks: count=%d err=%v", atkCount, err)
	}
}

// TestGuildSelfBattleNPCGuildFallback 加入单机 NPC 公会的普通成员虽无编队权限，
// 但在 GuildDeck 可见 NPC 防卫 5 槽并可正常开启演习。
func TestGuildSelfBattleNPCGuildFallback(t *testing.T) {
	ts, st, uid, sk, s0, s1 := newSelfBattleEnv(t)
	views, err := st.SearchGuilds(uid, "", "", "")
	if err != nil || len(views) == 0 {
		t.Fatalf("搜索 NPC 公会失败: %v", err)
	}
	gid := views[0].Guild.ID
	if _, err := st.JoinGuild(uid, gid, "join-npc-self"); err != nil {
		t.Fatal(err)
	}
	deckResp := gameJSON(t, ts.URL, "/guilds/deck", uid, sk, s0, s1, "", "_method=GET")
	gd := deckResp["data"].(map[string]any)["guild_deck"].(map[string]any)
	if len(gd) != 5 {
		t.Fatalf("NPC 公会成员 /guilds/deck 应展示 5 槽防卫, got %d", len(gd))
	}
	execResp := gameJSON(t, ts.URL, "/guilds/guild_quest_execute.json", uid, sk, s0, s1,
		"mode=self_battle&guild_id="+url.QueryEscape(gid)+"&difficulty_id=hard&h=10000&p=500&party_id=001", "_method=GET")
	bosses := execResp["boss_appear_table"].(map[string]any)["1"].([]any)
	if len(bosses) != 5 {
		t.Fatalf("NPC 公会演习 boss 数 = %d, want 5", len(bosses))
	}
	if bosses[0].(map[string]any)["interval_sec"].(float64) != 80 {
		t.Fatalf("hard 演习间隔应为 80s, got %v", bosses[0].(map[string]any)["interval_sec"])
	}
}
