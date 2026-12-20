// daily_shop_wire_test.go SHOP350-01：面包店每日 0 元购钻石包协议回放：
// 列表行契约、buy 领取入账、限购置灰与刷新回推。
package cn35game_test

import (
	"testing"
)

func TestDailyFreeDiamondShop(t *testing.T) {
	ts, st, _ := itemServer(t, t.TempDir())
	defer ts.Close()
	defer st.Close()
	uid, sk, s0, s1 := establishSession(t, ts.URL, "dev-daily-shop")

	// 列表：每日免费钻石行（id=1，100 钻）+ 每日免费徽章行（id=2，300 徽章）+ 刷新倒计时。
	data := gameData(t, ts.URL, "/red_diamond_shop/", uid, sk, s0, s1, "")
	rows := data["red_diamond_shop"].([]any)
	if len(rows) != 2 {
		t.Fatalf("商品行数量 = %d, want 2: %v", len(rows), rows)
	}
	row := rows[0].(map[string]any)
	if row["id"] != float64(1) || row["cost"] != float64(0) || row["cost_type"] != float64(0) || row["bought"] != false {
		t.Fatalf("每日钻石行字段: %v", row)
	}
	medalRow := rows[1].(map[string]any)
	if medalRow["id"] != float64(2) || medalRow["type_name"] != "medal" || medalRow["count"] != float64(300) ||
		medalRow["cost"] != float64(0) || medalRow["cost_type"] != float64(0) || medalRow["bought"] != false {
		t.Fatalf("每日徽章行字段: %v", medalRow)
	}
	info := data["red_diamond_shop_info"].(map[string]any)
	if info["refresh_time"].(float64) <= 0 {
		t.Fatalf("refresh_time 应为正: %v", info)
	}

	// 未知商品 → result:false。
	bad := gameJSON(t, ts.URL, "/red_diamond_shop/buy", uid, sk, s0, s1,
		"id=999", "_method=GET")
	if bad["result"] != false {
		t.Fatalf("未知商品应 result=false: %v", bad)
	}

	// 领取 id=1（钻石）：result:true、回推行集 id=1 bought=true / id=2 仍 false、user_coin 入账 100。
	buy := gameJSON(t, ts.URL, "/red_diamond_shop/buy", uid, sk, s0, s1,
		"id=1", "_method=GET")
	if buy["result"] != true {
		t.Fatalf("首购失败: %v", buy)
	}
	bdata := buy["data"].(map[string]any)
	if bdata["user_coin"].(map[string]any)["amount"] != float64(100) {
		t.Fatalf("入账金额: %v", bdata["user_coin"])
	}
	brows := bdata["red_diamond_shop"].([]any)
	if brows[0].(map[string]any)["bought"] != true || brows[1].(map[string]any)["bought"] != false {
		t.Fatalf("购买钻石后行状态: %v", brows)
	}

	// 同周期再领 id=1 → result:false（客户端弹 msg），余额不重复入账。
	again := gameJSON(t, ts.URL, "/red_diamond_shop/buy", uid, sk, s0, s1,
		"id=1", "_method=GET")
	if again["result"] != false || again["msg"] == nil {
		t.Fatalf("重复购买应 result=false+msg: %v", again)
	}
	coin := gameData(t, ts.URL, "/users/user_coin", uid, sk, s0, s1, "")["user_coin"].(map[string]any)["amount"]
	if coin != float64(100) {
		t.Fatalf("重复领取后余额 = %v", coin)
	}

	// 领取 id=2（每日 300 徽章）：user.medal +300，user_coin 仍为 100（不得被徽章余额覆写）。
	var medalBefore int64
	_ = st.DB().QueryRow(`SELECT amount FROM cn35_player_balances WHERE user_id=? AND currency='medal'`, uid).Scan(&medalBefore)
	buyMedal := gameJSON(t, ts.URL, "/red_diamond_shop/buy", uid, sk, s0, s1,
		"id=2", "_method=GET")
	if buyMedal["result"] != true {
		t.Fatalf("徽章首购失败: %v", buyMedal)
	}
	mdata := buyMedal["data"].(map[string]any)
	if mdata["user_coin"].(map[string]any)["amount"] != float64(100) {
		t.Fatalf("领取徽章后 user_coin 不得被覆写: %v", mdata["user_coin"])
	}
	if gotMedal := int64(mdata["user"].(map[string]any)["medal"].(float64)); gotMedal != medalBefore+300 {
		t.Fatalf("领取徽章后 user.medal = %d, want %d", gotMedal, medalBefore+300)
	}
	mrows := mdata["red_diamond_shop"].([]any)
	if mrows[0].(map[string]any)["bought"] != true || mrows[1].(map[string]any)["bought"] != true {
		t.Fatalf("两项均应为已购: %v", mrows)
	}
	// 同周期再领 id=2 → result:false，徽章余额不变。
	againMedal := gameJSON(t, ts.URL, "/red_diamond_shop/buy", uid, sk, s0, s1,
		"id=2", "_method=GET")
	if againMedal["result"] != false || againMedal["msg"] == nil {
		t.Fatalf("重复领徽章应 result=false+msg: %v", againMedal)
	}
	var medalAfter int64
	_ = st.DB().QueryRow(`SELECT amount FROM cn35_player_balances WHERE user_id=? AND currency='medal'`, uid).Scan(&medalAfter)
	if medalAfter != medalBefore+300 {
		t.Fatalf("重复领徽章后余额 = %d, want %d", medalAfter, medalBefore+300)
	}

	// 重读列表：两项 bought 标记均持久化（4 点周期内已购置灰）。
	reread := gameData(t, ts.URL, "/red_diamond_shop/", uid, sk, s0, s1, "")["red_diamond_shop"].([]any)
	if reread[0].(map[string]any)["bought"] != true || reread[1].(map[string]any)["bought"] != true {
		t.Fatalf("重读行应均为已购: %v", reread)
	}

	// 主人公日常入口：function_portal_list 五入口（对齐原版），面包店行
	// message 带 conf 页键+base。
	fp := gameData(t, ts.URL, "/users/function_portal", uid, sk, s0, s1, "")
	frows := fp["function_portal_list"].([]any)
	if len(frows) != 5 {
		t.Fatalf("function_portal_list = %v", frows)
	}
	var frow map[string]any
	for _, r := range frows {
		if r.(map[string]any)["texture_asset_name"] == "common/bnr_red_diamond_shop" {
			frow = r.(map[string]any)
		}
	}
	if frow == nil ||
		frow["show_page_message"] != "name=RedDiamondShop&base=Common/Pages/RedDiamondShopPage&method=Stack" {
		t.Fatalf("面包店入口行: %v", frows)
	}

	// 手动刷新：result:true、行集回推（库存周期不变仍已购）。
	ref := gameJSON(t, ts.URL, "/red_diamond_shop/refresh", uid, sk, s0, s1,
		"remain=60", "_method=GET")
	if ref["result"] != true {
		t.Fatalf("刷新失败: %v", ref)
	}
}
