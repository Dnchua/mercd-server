// guild_battle_wire.go GUILD350-06/07：会战应援/祈祷/出战战斗面。
//
// 客户端路径（客户端事实）：
//   - GET /battles/help、/battles/pray（响应读 animation_message）
//   - GET /battles/guild_quest_execute.json?mode=battle&guild_id=&guild_id_N=&difficulty_id=&party_id=
//   - execute 文档内 ap_use_url/result_url/lose_url 由服务端下发（本会战链
//     用 /battles/ 前缀，与剧情 /quests/ 链隔离）。
package cn35game

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Dnchua/mercd-server/server/internal/cardcatalog"
	"github.com/Dnchua/mercd-server/server/internal/cn35wire"
	"github.com/Dnchua/mercd-server/server/internal/httpapi"
)

// ---- 原服会战 execute 固定配置（GUILDCLOSE350/GC-05） ----
//
// 取证：artifacts/mlk-capture-201711/decrypted/{1,2,3}/battles_guild_quest_execute.json.json
// （契约 source_sha256 90d319ac…；3 条记录 / 1 种响应体）。以下项是**配置常量**，
// 不是该玩家的动态战况值；每项的客户端消费方都已核对：
//   - help_base_sec / help_sec_level_rate：助战单位可用时间公式
//     `helpAvailableTime = help_base_sec + unit.level * help_sec_level_rate`
//     （Quest.cs:2296-2298，单位秒）。
//   - seed_atack_rate：客户端只做「是否为 0」判定，决定魔宠攻击开关显隐
//     （Quest.cs:993）；量纲在国服客户端无消费方 → 原服 0.2 按配置常量下发，
//     实际伤害/加成口径仍由 GuildRules 与内部战斗逻辑决定（本文件不碰战斗数值）。
//   - battle_rank_help_level_rate：**整型倍率**，乘到 unit.initial_level
//     （Quest.cs:2064-2066、2265-2267）。
//   - guild_asset_help_level_base：助战单位 initial_level 基准
//     （PowerupButton.cs:169-171、AutoQuestPowerupButton.cs:143-145）。
//   - battle_help_initial_level：客户端无消费方；原服样本 = base*rate = 6〔推断〕，
//     契约只校验类型+数值，按同一算式下发以保持自洽。
//   - bp_storage_button=1：原服 /guilds/ 与 execute 两处样本同值（显示蓄水库入口）。
//   - flag_image_name="common/flag"：客户端 `textures[key]` 直取已打包素材
//     （Quest.cs:1061，decoded/assets/unity/common/flag.Android.unity3d），
//     缺失会 KeyNotFoundException，因此必须用原服同值。
const (
	gwHelpBaseSec             = 25
	gwHelpSecLevelRate        = 0.1
	gwSeedAtackRate           = 0.2
	gwGuildAssetHelpLevelBase = 3
	gwBattleRankHelpLevelRate = 2
	gwBPStorageButton         = 1
	gwFlagImageName           = "common/flag"
	// gwBattleBGM 会战战斗 BGM：原服样本 `sound/B-6`，且该资源名在
	// server/assets/cn350/bundles.txt 内（已核，客户端可加载）。
	gwBattleBGM = "sound/B-6"
)

// gwWeaponRateNames 武器相性 7 键的客户端展示顺序（QuestSelectPartsBase.cs:96-101）。
var gwWeaponRateNames = []string{"slash", "rush", "hit", "arrow", "magic", "gun", "heal"}

// gwWeaponRates 会战武器相性**倍率**（不是百分数）：客户端取 dec(rate)*100 后拼
// "%" 显示（QuestSelectPartsBase.cs:106-108），故 1.3 → 130%、1.0 → 100%。
// 原服样本 hit/arrow=1.3、其余 1.0。
// 〔推断〕样本只覆盖一场（2017-11-29 夜场）；weapon_rate_hash 的 normal/hard/
// very_hard/impossible 四档在样本里完全相同，故按「全场一表」下发。缺口：
// 缺其它时段/难度样本，无法证明是否随时段变化。
var gwWeaponRates = map[string]float64{
	"slash": 1, "rush": 1, "hit": 1.3, "arrow": 1.3, "magic": 1, "gun": 1, "heal": 1,
}

// gwWeaponRateDifficulties weapon_rate_hash 四档键（原服样本顺序）。
var gwWeaponRateDifficulties = []string{"normal", "hard", "very_hard", "impossible"}

// gwWeaponRateHashDoc quest.weapon_rate_hash：难度 → 7 键倍率表。
func gwWeaponRateHashDoc() map[string]any {
	out := map[string]any{}
	for _, d := range gwWeaponRateDifficulties {
		row := map[string]any{}
		for _, n := range gwWeaponRateNames {
			row[n+"_rate"] = gwWeaponRates[n]
		}
		out[d] = row
	}
	return out
}

// gwQuestWeaponRateFields 把同一张表平铺进 quest（quest.slash_rate 等 7 键）。
// 原服两处同源同值：quest.<w>_rate 与 quest.weapon_rate_hash[当前难度][<w>_rate]。
func gwQuestWeaponRateFields(dst map[string]any) {
	for _, n := range gwWeaponRateNames {
		dst[n+"_rate"] = gwWeaponRates[n]
	}
}

// gwSeedAttributeRatesDoc seed_attribute_rates（魔宠/召唤物属性倍率）。
// 消费方：SWFQuestCutin.cs:538（seed_at_rate 乘魔宠伤害）、
// SeedControllerPanel.cs:63-65（cost_rate/call_interval_rate 乘召唤消耗与间隔）、
// SWFQuestCutin.cs:589/773（seed_skill_value_percent 为**字符串**百分比或 null，
// 客户端 s(key,"") 取空串，null 可容忍）。原服样本全为中性 1 / null。
func gwSeedAttributeRatesDoc() map[string]any {
	return map[string]any{
		"seed_at_rate": 1, "seed_skill_value_percent": nil,
		"call_interval_rate": 1, "cost_rate": 1,
	}
}

// gwMessageCategoryKeys 结算回包 data.messages 的 7 个消息类别键
// （battles_attack.json::data.messages，顺序同原服键集）。
var gwMessageCategoryKeys = []string{
	"guild_comment", "guild_help", "battle_activity",
	"community_comment", "community_help", "community_raid_call", "user_comment",
}

// gwBattleMessagesDoc 结算回包的 data.messages 容器：空数组 = 本轮无新消息。
// 公会留言/应援流水属消息域（GC-08），此处只保证结构完整，不伪造内容。
func gwBattleMessagesDoc() map[string]any {
	out := map[string]any{}
	for _, k := range gwMessageCategoryKeys {
		out[k] = []any{}
	}
	return out
}

// gwBattleGuildDoc execute 回包 data.guild：与 /guilds/ 的 guild 文档同形
// （复用 guildDoc 单一实现，不另造一份），仅补两个场次/玩家态键：
//   - battle_id：原服 = 玩家当前战斗会话 id（execute 回包 data.guild.battle_id
//     与同一录包的 user.battle_id 同值）；我们无 user.battle_id 字段，下发刚签发
//     的会战 bid〔推断：语义取「当前出击会话」〕。
//   - bp_storage_button：1 = 显示蓄水库入口（原服两处样本同值）。
func gwBattleGuildDoc(view *GuildView, battleID string) map[string]any {
	if view == nil || view.Guild == nil {
		return nil
	}
	doc := guildDoc(view)
	doc["battle_id"] = battleID
	doc["bp_storage_button"] = gwBPStorageButton
	return doc
}

// gwHelpAnimationMessage 原服 animation_message 文案形状：应援「<会名>的SP +400」、
// 祈祷「<会名>魔宠的强化率 +2%」（decrypted/1/battles_help.json、battles_pray.json）。
// 客户端只整串显示（GuildTop.cs:804/844），不解析数值。
func gwHelpAnimationMessage(action, guildName string) string {
	if guildName == "" {
		guildName = "公会"
	}
	if action == "pray" {
		return fmt.Sprintf("%s魔宠的强化率 +%d%%", guildName,
			int(math.Round(GuildRules.PrayHPBonus*100)))
	}
	return fmt.Sprintf("%s的SP +%d", guildName, GuildRules.HelpSP)
}

// gwQuestDifficultyName 原服 difficulty_name 按**当前时段**命名（样本夜场为
// 「公会战(夜)」），不是 normal/hard/very_hard 的本地化文案。
func gwQuestDifficultyName(now time.Time) string {
	fi := GuildActableFieldIndex(now)
	if fi < 0 {
		fi = GuildFieldIndex(now)
	}
	if fi < 0 || fi >= len(GuildRules.Fields) {
		return "公会战"
	}
	return "公会战(" + GuildRules.Fields[fi].Name + ")"
}

// gwTargetLabel quest.name 的「vs <会名>(N个公会)」两段：主目标会名取
// battle_condition.guilds 里同 id 的行，N 取本次选中目标数（atk.TargetGuildIDs）。
// 〔推断〕原服只有一个样本（「vs 没事溜溜圈(2个公会)」，该场 battle_condition
// 列了 4 个会而文案是 2）——按「本次选中目标数」解释，无法排除「攻守双方会数」
// 等其它口径；缺口：缺 1 目标/3 目标出击的录包样本。契约只校验 string 类型。
func gwTargetLabel(atk *GWAttack, gw *GWView) (name string, count int) {
	name = "目标公会"
	count = len(atk.TargetGuildIDs)
	if count == 0 {
		count = 1
	}
	if gw != nil {
		for _, p := range gw.Participants {
			if p.GuildID == atk.TargetGuildID && p.Name != "" {
				name = p.Name
				break
			}
		}
	}
	return name, count
}

// gwHelpPrayHandler /battles/help|/battles/pray。
//
// 原服回包（decrypted/1/battles_help.json、battles_pray.json）：
// `{animation_message, data_query:{user:{bp}}, data:{battle_condition}}`。
// data_query 是客户端缓存**增量刷新**通道：DataCache.UpdateDataByResponse→
// AddWithQuery（DataCache.cs:321-353、397-404）把 {data_key:{field:value}} 合并进
// 缓存并触发 RequireDocumentUpdated，应援/祈祷后 BP 变化即由此驱动 GuildTop 重画。
func gwHelpPrayHandler(dep Deps, action string) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		gp, cost, err := dep.Guild.GWHelpPray(req.UserID, action,
			req.Query.Get("op_key"), guildWireNow(dep))
		if err != nil {
			return cn35wire.MarshalJSON(guildErrModal(err))
		}
		snap, serr := dep.Accounts.Snapshot(req.UserID)
		if serr != nil {
			return nil, serr
		}
		gw, err := dep.Guild.GWState(req.UserID, guildWireNow(dep))
		if err != nil {
			return nil, err
		}
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": "battles_" + action,
			"gp": gp, "bp_cost": cost,
		}
		guildName, _ := snap.User["guild_name"].(string)
		if gw != nil {
			for _, p := range gw.Participants {
				if p.Joined {
					guildName = p.Name
					break
				}
			}
		}
		msg := gwHelpAnimationMessage(action, guildName)
		return cn35wire.MarshalJSON(map[string]any{
			"status":            "success",
			"animation_message": msg,
			"data_query": map[string]any{
				"user": map[string]any{"bp": snap.User["bp"]},
			},
			"data": map[string]any{
				"user":             snap.User,
				"battle_condition": battleConditionDoc(gw),
				"guild_war": map[string]any{
					"action": action, "gp_delta": gp, "bp_cost": cost,
				},
			},
		})
	})
}

// gwExecuteHandler GET /battles/guild_quest_execute.json：mode=battle 的
// 会战出战建档。响应文档与剧情 execute 同形（QuestExecuteDocument 统一解析），
// 敌方怪组 = 目标公会防卫卡组快照。
func gwExecuteHandler(dep Deps) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		q := req.Query
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": "guild_quest_execute",
			"mode": q.Get("mode"), "guild_id": q.Get("guild_id"),
			"difficulty_id": q.Get("difficulty_id"), "party_id": q.Get("party_id"),
		}
		if mode := q.Get("mode"); mode != "battle" {
			return cn35wire.MarshalJSON(guildModal("无法战斗", "不支持的战斗模式"))
		}
		diff := q.Get("difficulty_id")
		if diff == "" {
			diff = "normal"
		}
		// 目标集合：主攻 guild_id + guild_id_1..N 附加（服务端逐个验证同组）。
		targetGuildID := q.Get("guild_id")
		var extraTargets []string
		for i := 1; ; i++ {
			v := q.Get("guild_id_" + strconv.Itoa(i))
			if v == "" {
				break
			}
			extraTargets = append(extraTargets, v)
		}
		ordinal, err := ParsePartyOrdinal(q.Get("party_id"))
		if err != nil {
			return cn35wire.MarshalJSON(guildModal("无法战斗", "编队编号无效"))
		}
		if dep.Catalog == nil {
			return nil, fmt.Errorf("cn35: 公会战缺 Catalog")
		}
		atk, units, seeds, err := dep.Guild.GWAttackOpen(req.UserID, targetGuildID,
			extraTargets, diff, ordinal, 5, q.Get("op_key"), guildWireNow(dep))
		if err != nil {
			return cn35wire.MarshalJSON(guildErrModal(err))
		}
		snap, serr := dep.Accounts.Snapshot(req.UserID)
		if serr != nil {
			return nil, serr
		}
		// battle_condition 组内公会（原服 quest.name 的 N 与本组会名口径〔推断〕）。
		gw, gwerr := dep.Guild.GWState(req.UserID, guildWireNow(dep))
		if gwerr != nil {
			return nil, gwerr
		}
		doc, err := buildGWExecuteDoc(dep, atk, units, seeds, snap, gw)
		if err != nil {
			return nil, err
		}
		c.Decoded["battle_id"] = atk.BattleID
		return cn35wire.MarshalJSON(doc)
	})
}

// gwDifficultyBattleBP 难度面板千分比（normal/hard/very_hard），
// 供防卫魔宠与小怪共用缩放。
func gwDifficultyBattleBP(difficulty string) (hpBP, atBP int) {
	hpBP = GuildRules.DifficultyHpBP[difficulty]
	atBP = GuildRules.DifficultyAtBP[difficulty]
	if hpBP == 0 {
		hpBP = 1000
	}
	if atBP == 0 {
		atBP = 1000
	}
	return hpBP, atBP
}

// defenseMonsterScale 读取防卫魔宠有效体型（RealScale → Scale → 1.0）。
func defenseMonsterScale(d GWDefenseMonster) float64 {
	for _, p := range []*string{d.RealScale, d.Scale} {
		if p == nil {
			continue
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(*p), 64); err == nil && f > 0 {
			return f
		}
	}
	return 1.0
}

// gwBossPowerReward 防卫大怪击杀 SP 奖励（对齐原服 1.mlk 80~360 量级）。
func gwBossPowerReward(m *cardcatalog.Monster) int {
	switch m.Rare {
	case 4:
		return 360
	case 3:
		return 240
	case 2:
		return 160
	default:
		return 80
	}
}

// gwBossAppearList 防卫快照 → boss_appear_table 波次 1 的大怪文档列。
// 客户端 Quest.cs WatchBattleBossAppearTable：boss 按 interval_sec
// 逐只出场；OnBattleBossDead 里 spawned boss 全灭且文档耗尽 → Clear()，
// 即「大魔宠击杀完即算完成战斗」的下发面。
//
// 数值与原服 1.mlk /battles/guild_quest_execute.json 及 Piece.cs 同口径：
//   - monsters[id] 下发魔宠真实 base_hp/base_at；
//   - powerup_rate = scale × DefenseSlotRate(slot) × (1 + 敌方祈祷比率)；
//   - 当 HP 与 AT 祈祷系数相同时直接走 powerup_rate（与原服零偏差）；
//     若 HP/AT 祈祷系数不等则折入 params 分别缩放。
//   - interval_sec：单目标/演习每波 1 只，间隔为难度间隔（120/80/40s）；
//     多目标按目标数同波齐出（波内 0.4s，波间 120/80/40s）。
func gwBossAppearList(atk *GWAttack, dep Deps) ([]any, error) {
	interval := GuildRules.DifficultyWaveIntervalSec[atk.Difficulty]
	if interval <= 0 {
		interval = 120
	}
	total := GuildRules.BattleBossTotal
	if total <= 0 {
		total = len(atk.DefenseSnapshot)
	}
	// 多目标出击时按目标公会轮转取材：总量上限截断也保证每个
	// 已收费目标都有防卫怪出场（顺序截断会把后排目标整场吃掉，
	// 但其 GP 在结算时仍被掠夺）。
	byGuild := map[string][]GWDefenseMonster{}
	guildOrder := []string{}
	for _, d := range atk.DefenseSnapshot {
		if _, ok := byGuild[d.GuildID]; !ok {
			guildOrder = append(guildOrder, d.GuildID)
		}
		byGuild[d.GuildID] = append(byGuild[d.GuildID], d)
	}
	groupWidth := len(guildOrder)
	if groupWidth <= 0 {
		groupWidth = 1
	}
	picked := []GWDefenseMonster{}
	for len(picked) < total && len(guildOrder) > 0 {
		next := guildOrder[:0]
		for _, g := range guildOrder {
			if len(byGuild[g]) == 0 {
				continue
			}
			picked = append(picked, byGuild[g][0])
			byGuild[g] = byGuild[g][1:]
			if len(byGuild[g]) > 0 {
				next = append(next, g)
			}
			if len(picked) >= total {
				break
			}
		}
		guildOrder = next
	}
	out := []any{}
	for i, d := range picked {
		m, err := dep.Catalog.Monster(d.MonsterID)
		if err != nil {
			return nil, fmt.Errorf("防卫魔宠模板缺失 %d: %w", d.MonsterID, err)
		}
		scale := defenseMonsterScale(d)
		slotRate := DefenseSlotRate(d.Slot)
		hpMult := 1.0 + d.HPBonus
		atMult := 1.0 + d.ATBonus
		if hpMult < 0.01 {
			hpMult = 0.01
		}
		if atMult < 0.01 {
			atMult = 0.01
		}
		var gap any = interval
		if groupWidth > 1 && (i+1)%groupWidth != 0 && i != len(picked)-1 {
			gap = 0.4 // 多目标同波齐出（原服 1.mlk 为 0.4s）
		}
		entry := map[string]any{
			"id":           d.MonsterID,
			"batch":        MonsterBatch(d.MonsterID),
			"scale":        scale,
			"footY":        (i % 3) * 20,
			"gauge":        true,
			"interval_sec": gap,
			"rewards":      []any{map[string]any{"key": "power", "count": gwBossPowerReward(m)}},
		}
		if math.Abs(d.HPBonus-d.ATBonus) <= 1e-9 {
			entry["powerup_rate"] = math.Round(scale*slotRate*hpMult*10000) / 10000
		} else {
			baseDoc := BattleMonsterDoc(m)
			baseHP := docF(baseDoc, "hp", float64(GuildRules.DefenseHPBase))
			baseAT := docF(baseDoc, "at", float64(GuildRules.DefenseATBase))
			effHP := int(math.Round(baseHP * scale * slotRate * hpMult))
			effAT := int(math.Round(baseAT * scale * slotRate * atMult))
			if effHP < 1 {
				effHP = 1
			}
			if effAT < 1 {
				effAT = 1
			}
			entry["powerup_rate"] = 1.0
			entry["params"] = storyMonsterParams(m, effHP, effAT)
		}
		out = append(out, entry)
	}
	return out, nil
}

// gwTrashAppearTable 小怪 appear_table（波次 1）：DifficultyTrashTotal
// 条数按固定间隔持续出场（1000ms 起每 4000ms 一只，对齐原服 1.mlk 节奏），
// 每只击杀给 110 SP。击杀不推进波次（wave_clear_pt 缺省 0），胜利只由 boss 表驱动。
func gwTrashAppearTable(atk *GWAttack, dep Deps, bossGroups int) (map[string]any, error) {
	_ = bossGroups
	total := GuildRules.DifficultyTrashTotal[atk.Difficulty]
	if total <= 0 || len(GuildRules.TrashMonsterIDs) == 0 {
		return map[string]any{}, nil
	}
	hpBP, atBP := gwDifficultyBattleBP(atk.Difficulty)
	wm := map[string]any{}
	for idx := 0; idx < total; idx++ {
		mid := GuildRules.TrashMonsterIDs[idx%len(GuildRules.TrashMonsterIDs)]
		m, err := dep.Catalog.Monster(mid)
		if err != nil {
			return nil, fmt.Errorf("小怪模板缺失 %d: %w", mid, err)
		}
		params := storyMonsterParams(m, 0, 0)
		scaleParamKeys(params, []string{"hp", "life"}, hpBP)
		scaleParamKeys(params, []string{"at", "atk", "seed_at"}, atBP)
		ms := 1000 + idx*4000
		wm[strconv.Itoa(ms)] = map[string]any{
			"id": mid, "scale": 1.0, "powerup_rate": 1.0,
			"gauge": false, "params": params,
			"rewards": []any{map[string]any{"key": "power", "count": 110}},
		}
	}
	return wm, nil
}

// gwMonsterDocs 收集 boss + 小怪引用的魔宠模板文档（monsters 键）。
func gwMonsterDocs(ids []int, dep Deps) (map[string]any, error) {
	monsters := map[string]any{}
	for _, mid := range ids {
		key := strconv.Itoa(mid)
		if _, ok := monsters[key]; ok {
			continue
		}
		m, err := dep.Catalog.Monster(mid)
		if err != nil {
			return nil, fmt.Errorf("魔宠模板缺失 %d: %w", mid, err)
		}
		monsters[key] = BattleMonsterDoc(m)
	}
	return monsters, nil
}

// buildGWExecuteDoc 会战 execute 文档（剧情 execute 键集同形下发；原服
// /battles/guild_quest_execute.json 为**扁平根对象**，data 只含 user+guild）。
func buildGWExecuteDoc(dep Deps, atk *GWAttack, units []UnitRecord,
	seeds []MonsterRecord, snap *PlayerSnapshot, gw *GWView) (map[string]any, error) {
	return buildGWExecuteDocWithMode(dep, atk, units, seeds, snap, gw, false, "")
}

func buildGWExecuteDocWithMode(dep Deps, atk *GWAttack, units []UnitRecord,
	seeds []MonsterRecord, snap *PlayerSnapshot, gw *GWView,
	selfBattle bool, selfGuildName string) (map[string]any, error) {
	cat, err := loadQuestCatalog(dep.AssetsDir)
	if err != nil {
		return nil, fmt.Errorf("会战关卡目录不可用: %w", err)
	}
	// 防卫魔宠 → boss_appear_table（大怪，击杀完即 Clear）；
	// 小怪 → appear_table 单波时间轴（ms 出场，无总时长限制）。
	bossList, err := gwBossAppearList(atk, dep)
	if err != nil {
		return nil, err
	}
	bossGroups := (len(bossList) + 1) / 2
	trashWave, err := gwTrashAppearTable(atk, dep, bossGroups)
	if err != nil {
		return nil, err
	}
	appearTable := map[string]any{"1": trashWave}
	bossAppearTable := map[string]any{"1": bossList}
	monsterIDs := append([]int{}, MonsterIDsInAppearTable(appearTable)...)
	for _, d := range atk.DefenseSnapshot {
		monsterIDs = append(monsterIDs, d.MonsterID)
	}
	monsters, err := gwMonsterDocs(monsterIDs, dep)
	if err != nil {
		return nil, err
	}
	// 参战单位文档。
	skillsByUnit, err := skillsByUnitFor(dep, atk.UserID)
	if err != nil {
		return nil, err
	}
	fateEntries := fateEntriesFor(dep, atk.UserID)
	unitDocs := make([]any, 0, len(units))
	for _, r := range units {
		cu, err := dep.Catalog.Unit(r.UnitID)
		if err != nil {
			return nil, err
		}
		udoc, err := buildUnitDoc(r, cu)
		if err != nil {
			return nil, err
		}
		baseHP, _ := udoc["hp"].(int)
		baseAT, _ := udoc["at"].(int)
		applyUnitSkills(udoc, cu.Rare, r.DuplicatedCount, skillsByUnit[r.UnitID])
		ApplyUnitFateBuffs(udoc, cu.Element, fateEntries)
		if atk.Effects.Version == 1 {
			udoc["hp"] = int(float64(udoc["hp"].(int)) * atk.Effects.UnitHP)
			udoc["at"] = int(float64(udoc["at"].(int)) * atk.Effects.UnitAT)
			if toughness, ok := udoc["taghness"].(float64); ok {
				udoc["taghness"] = toughness * atk.Effects.UnitToughness
			}
		} else if atk.Effects.Version >= 2 {
			if atk.Effects.UnitHP > 1 {
				udoc["hp"] = int(docF(udoc, "hp", 0)) + int(math.Round(float64(baseHP)*(atk.Effects.UnitHP-1)))
			}
			if atk.Effects.UnitAT > 1 {
				udoc["at"] = int(docF(udoc, "at", 0)) + int(math.Round(float64(baseAT)*(atk.Effects.UnitAT-1)))
			}
		}
		unitDocs = append(unitDocs, udoc)
	}
	// asset_names：公共段 + 单位三件套 + 敌怪三件套 + 参战魔宠贴图 + 背景，全程严格去重
	// （客户端 textures.Add 遇到重复键即抛 ArgumentException 导致加载失败）。
	assets := make([]string, 0, len(cat.Defaults.AssetNamesCommon)+len(units)*3+len(monsterIDs)*3+8)
	declared := map[string]bool{}
	addAsset := func(name string) {
		if name == "" || declared[name] {
			return
		}
		declared[name] = true
		assets = append(assets, name)
	}
	for _, a := range cat.Defaults.AssetNamesCommon {
		addAsset(a)
	}
	for _, r := range units {
		addAsset(fmt.Sprintf("unit/unit_%d", r.UnitID))
		addAsset(fmt.Sprintf("unit/unit_btn_%d", r.UnitID))
		addAsset(fmt.Sprintf("unit/unit_large_%d", r.UnitID))
	}
	for _, ud := range unitDocs {
		udoc := ud.(map[string]any)
		for _, k := range []string{"attack_effect", "target_effect"} {
			if e, _ := udoc[k].(string); e != "" {
				addAsset(e)
			}
		}
	}
	for _, mid := range monsterIDs {
		addAsset(fmt.Sprintf("monster/monster_%d", mid))
		addAsset(fmt.Sprintf("monster/monster_btn_%d", mid))
		addAsset(fmt.Sprintf("monster/monster_large_ns_%d", mid))
	}
	for _, m := range seeds {
		addAsset(fmt.Sprintf("monster/monster_btn_%d", m.MonsterID))
		addAsset(fmt.Sprintf("monster/monster_large_ns_%d", m.MonsterID))
	}
	// 背景/BGM：保留客户端已打包资源 background1_1 与 sound/B-6。
	addAsset("background/background1_1")
	addAsset(gwBattleBGM)
	helpTable := map[string]any{}
	timezone := map[string]any{"1": 1}
	waveConf := map[string]any{"1": map[string]any{"length": 100000}}
	bid := atk.BattleID
	initialSP := BattleMinInitialPower
	if atk.Effects.Version > 0 {
		initialSP = atk.Effects.InitialSP
	}
	questID := atk.TargetGuildID
	questMode := "battle"
	questName := ""
	difficultyName := ""
	continuable := false
	if selfBattle {
		questMode = "self_battle"
		name := selfGuildName
		if name == "" {
			name = "本公会"
		}
		questName = fmt.Sprintf("vs %s(演习)", name)
		difficultyName = "公会战演习"
		// SWFQuestLose.cs:356/713 为 isSelfGuildBattle 提供免费无钻续关按钮。
		continuable = true
	} else {
		targetName, groupCount := gwTargetLabel(atk, gw)
		questName = fmt.Sprintf("vs %s(%d个公会)", targetName, groupCount)
		difficultyName = gwQuestDifficultyName(guildWireNow(dep))
	}
	questDoc := map[string]any{
		"id": questID, "name": questName,
		"mode":                questMode,
		"use_ap":              atk.BPCost,
		"difficulty_id":       atk.Difficulty,
		"difficulty_name":     difficultyName,
		"background_id":       1,
		"initial_power":       initialSP,
		"unit_count_limit":    5,
		"seed_atack_rate":     gwSeedAtackRate,
		"help_base_sec":       gwHelpBaseSec,
		"help_sec_level_rate": gwHelpSecLevelRate,
		"unit_help_rate":      1.0,
		"continuable":         continuable,
		"wave_conf":           waveConf,
		"background":          cat.Defaults.Background,
		"powerup_conf":        cat.Defaults.PowerupConf,
		"weapon_rate_hash":    gwWeaponRateHashDoc(),
	}
	gwQuestWeaponRateFields(questDoc)
	data := map[string]any{"user": snap.User}
	if dep.Guild != nil {
		gv, gerr := dep.Guild.MyGuild(atk.UserID)
		if gerr != nil {
			return nil, fmt.Errorf("会战出击读公会视图失败: %w", gerr)
		}
		if gdoc := gwBattleGuildDoc(gv, bid); gdoc != nil {
			data["guild"] = gdoc
		}
	}
	mainChar := cat.Defaults.MainCharacter
	if atk.Effects.Version >= 2 {
		mainChar = CloneMainCharacterWithBuff(cat.Defaults.MainCharacter, atk.Effects.MainHPBonus)
	}
	helpBase := gwGuildAssetHelpLevelBase
	if atk.Effects.Version >= 2 && atk.Effects.HelpLevelBase > 0 {
		helpBase = atk.Effects.HelpLevelBase
	}
	out := map[string]any{
		"user":                        snap.User,
		"quest":                       questDoc,
		"units":                       unitDocs,
		"monsters":                    monsters,
		"main_character":              mainChar,
		"appear_table":                appearTable,
		"boss_appear_table":           bossAppearTable,
		"help_table":                  helpTable,
		"timezone_table":              timezone,
		"asset_names":                 assets,
		"bgm_name":                    gwBattleBGM,
		"exp":                         0,
		"clear_count":                 0,
		"flag_image_name":             gwFlagImageName,
		"rush_started":                nil,
		"rush_ended":                  nil,
		"seed_attribute_rates":        gwSeedAttributeRatesDoc(),
		"guild_asset_help_level_base": helpBase,
		"battle_rank_help_level_rate": gwBattleRankHelpLevelRate,
		"battle_help_initial_level":   helpBase * gwBattleRankHelpLevelRate,
		"battle_log":                  false,
		"data":                        data,
	}
	if selfBattle {
		// 训练机模拟战：零 BP 消耗、零 GP 结算、无败北上报；URL 必须带 query
		// 以便客户端直接拼 &time= / &quest_help_enable=false。
		selfQuery := "?guild_id=" + url.QueryEscape(atk.TargetGuildID) +
			"&difficulty_id=" + url.QueryEscape(atk.Difficulty) +
			"&mode=self_battle"
		out["ap_use_url"] = "/guilds/self_battle_start" + selfQuery
		out["result_url"] = "/guilds/self_battle_result" + selfQuery
		out["next_page_message"] = "name=GuildDeck&base=Common/Pages/GuildDeck"
	} else {
		callQuery := "?guild_id=" + url.QueryEscape(atk.TargetGuildID) +
			"&difficulty_id=" + url.QueryEscape(atk.Difficulty) +
			"&bid=" + url.QueryEscape(bid)
		out["ap_use_url"] = "/battles/bp_use" + callQuery
		out["result_url"] = "/battles/attack" + callQuery
		out["lose_url"] = "/battles/lose?bid=" + url.QueryEscape(bid)
		out["next_page_message"] = "name=GuildTop&base=Common/Pages/GuildTop"
	}
	return out, nil
}

// gwUseAPHandler /battles/use_ap 与 /battles/bp_use（原服 BP 付点）**同一处理器**：
// 都走 GWAttackPay 的 prepared→bp_paid 条件更新，BP 已在 GWAttackOpen 开战时扣，
// 重放/终态一律视为成功（幂等），不另造第二套扣点。原服 /battles/bp_use 回包只有
// {"status":"success"}（decrypted/1/battles_bp_use.json），这里保留 data.user 供
// 客户端缓存刷新（多余键客户端忽略）。
func gwUseAPHandler(dep Deps, endpoint string) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		bid := req.Query.Get("bid")
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": endpoint, "bid": bid,
		}
		if bid == "" {
			return cn35wire.MarshalJSON(statusDoc("error"))
		}
		atk, err := dep.Guild.GWAttackPay(req.UserID, bid)
		switch {
		case errors.Is(err, ErrGWAttackNotFound), errors.Is(err, ErrGWAttackState):
			return cn35wire.MarshalJSON(statusDoc("error"))
		case err != nil:
			return nil, err
		}
		snap, serr := dep.Accounts.Snapshot(req.UserID)
		if serr != nil {
			return nil, serr
		}
		c.Decoded["status"] = atk.Status
		return cn35wire.MarshalJSON(map[string]any{
			"status": "success",
			"data":   map[string]any{"user": snap.User},
		})
	})
}

// gwResultHandler /battles/result（重建路径）与 /battles/attack（原服胜利上报）
// **同一处理器**：都走 GWAttackSettle 结算事务与幂等重放，不另造第二套结算。
//
// 回包按原服 /battles/attack 骨架下发（decrypted/1/battles_attack.json）：
// `{status, total_gp, party_event:null, data:{messages,user,battle_condition}}`。
// 结构在所有路径（含 error）保持一致：客户端 SWFQuestClear 只认
// success/already_received，其余键仅用于缓存刷新与结算屏展示；错误路径回
// status=error + total_gp 0，不伪造成功。
func gwResultHandler(dep Deps, endpoint string) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		bid := req.Query.Get("bid")
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": endpoint,
			"bid": bid, "time": req.Query.Get("time"), "mc": req.Query.Get("mc"),
		}
		status := "error"
		var res *GWSettleResult
		if bid != "" {
			r, err := dep.Guild.GWAttackSettle(req.UserID, bid, true, 0)
			switch {
			case errors.Is(err, ErrGWAttackNotFound), errors.Is(err, ErrGWAttackState):
				// 伪造/跨账号 bid 或状态不允许：保持 status=error（客户端进入其
				// 重试循环即拒绝语义；合法客户端不会走到）。
			case err != nil:
				return nil, err
			default:
				res = r
				status = "success"
				if r.Already {
					status = "already_received"
				}
			}
		}
		snap, serr := dep.Accounts.Snapshot(req.UserID)
		if serr != nil {
			return nil, serr
		}
		gw, gwerr := dep.Guild.GWState(req.UserID, guildWireNow(dep))
		if gwerr != nil {
			return nil, gwerr
		}
		// 结算屏展示键（SWFQuestClear.cs:381-407）：total_gp = 固定胜场 GP +
		// 当场掠夺 GP，spend_time 回显客户端上行用时。
		var totalGP int64
		if res != nil {
			totalGP = res.GPDelta + res.Plundered
		}
		c.Decoded["status"] = status
		return cn35wire.MarshalJSON(map[string]any{
			"status": status,
			"data": map[string]any{
				"user":             snap.User,
				"messages":         gwBattleMessagesDoc(),
				"battle_condition": battleConditionDoc(gw),
			},
			"total_gp":          totalGP,
			"party_event":       nil,
			"next_page_message": "name=GuildTop&base=Common/Pages/GuildTop",
			"spend_time":        int(queryFloat(req.Query, "time")),
		})
	})
}

// gwLoseHandler /battles/lose：败北上报（幂等）。
func gwLoseHandler(dep Deps) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		bid := req.Query.Get("bid")
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": "battles_lose", "bid": bid,
		}
		if bid == "" {
			return cn35wire.MarshalJSON(statusDoc("error"))
		}
		_, err := dep.Guild.GWAttackSettle(req.UserID, bid, false, 0)
		switch {
		case errors.Is(err, ErrGWAttackNotFound), errors.Is(err, ErrGWAttackState):
			return cn35wire.MarshalJSON(statusDoc("error"))
		case err != nil:
			return nil, err
		}
		return cn35wire.MarshalJSON(statusDoc("success"))
	})
}

// ---- 公会战演习（训练机：mode=self_battle）----
//
// 客户端链路（GuildDeck.cs → BattleQuestSelectParts.cs → QuestExecuteDocument.cs:237）：
//   1. GuildDeck 点击「公会战演习」→ 弹窗选 helpList(应援 SP) 与 prayList(敌方祈祷 %)；
//   2. BattleSelect 选难度（normal/hard/very_hard）与同伴编队，发：
//      GET /guilds/guild_quest_execute.json?mode=self_battle&guild_id=&difficulty_id=&h=&p=&party_id=
//   3. 开战后调 ap_use_url（零 BP 消耗），胜利调 result_url（零 GP 污染），
//      败北在客户端直接提供免费无钻续关按钮（SWFQuestLose.cs:356/713，依赖 quest.mode="self_battle" 与 continuable=true）。

func parseSelfBattleHelpSP(raw string) int {
	clean := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if clean == "" {
		return 0
	}
	v, err := strconv.Atoi(clean)
	if err != nil || v < 0 {
		return 0
	}
	if v > 1000000 {
		v = 1000000
	}
	return v
}

func parseSelfBattlePrayPercent(raw string) float64 {
	clean := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "%", ""), ",", ""))
	if clean == "" {
		return 0
	}
	v, err := strconv.ParseFloat(clean, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100000 {
		v = 100000
	}
	return v
}

// resolveSelfBattleParty 只读解析玩家指定序号的出战编队（与 resolvePartyTx 同口径）。
func resolveSelfBattleParty(dep Deps, userID string, ordinal, unitLimit int) ([]UnitRecord, []MonsterRecord, error) {
	if dep.Decks == nil || dep.Inventory == nil {
		return nil, nil, fmt.Errorf("cn35: 演习缺编队或库存依赖")
	}
	decks, err := dep.Decks.Decks(userID)
	if err != nil {
		return nil, nil, err
	}
	if ordinal < 1 || ordinal > len(decks) {
		return nil, nil, ErrDeckNotFound
	}
	deck := decks[ordinal-1]
	allUnits, err := dep.Inventory.Units(userID)
	if err != nil {
		return nil, nil, err
	}
	unitByID := make(map[int]UnitRecord, len(allUnits))
	for _, u := range allUnits {
		unitByID[u.UnitID] = u
	}
	units := make([]UnitRecord, 0, len(deck.Slots))
	seen := map[int]bool{}
	for _, s := range deck.Slots {
		if strings.TrimSpace(s) == "" {
			continue
		}
		uid, err := strconv.Atoi(s)
		if err != nil || uid <= 0 {
			return nil, nil, ErrDeckUnitNotOwned
		}
		if seen[uid] {
			return nil, nil, ErrDeckDuplicate
		}
		seen[uid] = true
		rec, ok := unitByID[uid]
		if !ok {
			return nil, nil, ErrDeckUnitNotOwned
		}
		units = append(units, rec)
	}
	if len(units) == 0 {
		return nil, nil, ErrDeckEmpty
	}
	if unitLimit > 0 && len(units) > unitLimit {
		return nil, nil, ErrDeckUnitCount
	}
	allMons, err := dep.Inventory.Monsters(userID)
	if err != nil {
		return nil, nil, err
	}
	monByUUID := make(map[string]MonsterRecord, len(allMons))
	for _, m := range allMons {
		monByUUID[m.UUID] = m
	}
	seeds := make([]MonsterRecord, 0, len(units))
	for _, u := range units {
		if u.MonsterUUID == "" {
			continue
		}
		if m, ok := monByUUID[u.MonsterUUID]; ok {
			seeds = append(seeds, m)
		}
	}
	return units, seeds, nil
}

// gwSelfBattleExecuteHandler GET /guilds/guild_quest_execute.json：mode=self_battle。
// 零 BP 消耗、不受会战时段限制、不写入真实会战出击/战绩台账。
// h（应援 SP）加给我方初始 SP；p（祈祷百分比）加给敌方防卫魔宠的 HP 与 AT。
func gwSelfBattleExecuteHandler(dep Deps) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		q := req.Query
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": "guild_self_battle_execute",
			"mode": q.Get("mode"), "guild_id": q.Get("guild_id"),
			"difficulty_id": q.Get("difficulty_id"), "party_id": q.Get("party_id"),
			"h": q.Get("h"), "p": q.Get("p"),
		}
		if mode := q.Get("mode"); mode != "self_battle" {
			return cn35wire.MarshalJSON(guildModal("无法演习", "不支持的演习战斗模式"))
		}
		diff := q.Get("difficulty_id")
		if diff == "" {
			diff = "normal"
		}
		switch diff {
		case "normal", "hard", "very_hard":
		default:
			return cn35wire.MarshalJSON(guildErrModal(ErrGWDifficulty))
		}
		ordinal, err := ParsePartyOrdinal(q.Get("party_id"))
		if err != nil {
			return cn35wire.MarshalJSON(guildModal("无法演习", "编队编号无效"))
		}
		if dep.Catalog == nil {
			return nil, fmt.Errorf("cn35: 公会战演习缺 Catalog")
		}
		view, err := dep.Guild.MyGuild(req.UserID)
		if err != nil {
			return nil, err
		}
		if view == nil || view.Guild == nil {
			return cn35wire.MarshalJSON(guildErrModal(ErrGuildNoMember))
		}
		if reqGID := q.Get("guild_id"); reqGID != "" && reqGID != view.Guild.ID {
			return cn35wire.MarshalJSON(guildErrModal(ErrGWTarget))
		}
		units, seeds, err := resolveSelfBattleParty(dep, req.UserID, ordinal, 5)
		if err != nil {
			switch {
			case errors.Is(err, ErrDeckNotFound), errors.Is(err, ErrDeckEmpty),
				errors.Is(err, ErrDeckUnitNotOwned), errors.Is(err, ErrDeckDuplicate),
				errors.Is(err, ErrDeckUnitCount):
				return cn35wire.MarshalJSON(guildModal("无法演习", "请先配置有效的出战同伴编队。"))
			default:
				return nil, err
			}
		}
		// 敌方防卫魔宠：优先取本人在 GuildDeck 配置的防卫编队（槽位 0..4）；
		// 未设防时回退同公会防卫快照（例如加入 NPC 公会的成员），仍空则弹窗提示。
		helpSP := parseSelfBattleHelpSP(q.Get("h"))
		prayPct := parseSelfBattlePrayPercent(q.Get("p"))
		prayRatio := prayPct / 100.0

		slots, err := dep.Guild.DefenseOf(req.UserID)
		if err != nil {
			return nil, err
		}
		defense := make([]GWDefenseMonster, 0, len(slots))
		for _, s := range slots {
			defense = append(defense, GWDefenseMonster{
				OwnerUserID: req.UserID,
				Slot:        s.Slot,
				MonsterUUID: s.MonsterUUID,
				MonsterID:   s.MonsterID,
				Level:       s.Level,
				Scale:       s.Scale,
				RealScale:   s.RealScale,
				GuildID:     view.Guild.ID,
				HPBonus:     prayRatio,
				ATBonus:     prayRatio,
			})
		}
		if len(defense) == 0 {
			fallback, ferr := dep.Guild.DefenseSnapshot(view.Guild.ID)
			if ferr != nil {
				return nil, ferr
			}
			for i, d := range fallback {
				if i >= 5 {
					break
				}
				d.Slot = i
				d.HPBonus = prayRatio
				d.ATBonus = prayRatio
				defense = append(defense, d)
			}
		}
		if len(defense) == 0 {
			return cn35wire.MarshalJSON(guildModal("无法演习", "请先设置至少1只防御魔宠后再开启公会战演习。"))
		}
		// 己方设施加成 + 演习应援 SP（与真实会战 GWAttackOpen 口径一致；祈祷仅作用于敌方防卫魔宠）。
		effects := GWEffects{
			Version:       2,
			InitialSP:     BattleMinInitialPower + helpSP,
			UnitHP:        1,
			UnitAT:        1,
			UnitToughness: 1,
			MainHPBonus:   400,
			HelpLevelBase: 1,
		}
		for typ, eq := range view.Equipments {
			if eq == nil {
				continue
			}
			lvl := eq.Level
			bonus := float64(lvl) * GuildRules.EquipUnitBonusPerLevel
			switch typ {
			case "sp":
				effects.InitialSP += lvl * GuildRules.EquipSPPerLevel
			case "hp":
				effects.UnitHP += bonus
			case "at":
				effects.UnitAT += bonus
			case "taghness":
				effects.MainHPBonus = 400 * lvl
				effects.HelpLevelBase = GuildFacilityHelpLevelBase(lvl)
			}
		}
		snap, serr := dep.Accounts.Snapshot(req.UserID)
		if serr != nil {
			return nil, serr
		}
		atk := &GWAttack{
			BattleID:        "self-" + view.Guild.ID,
			UserID:          req.UserID,
			GuildID:         view.Guild.ID,
			TargetGuildID:   view.Guild.ID,
			TargetGuildIDs:  []string{view.Guild.ID},
			Difficulty:      diff,
			BPCost:          0,
			DefenseSnapshot: defense,
			Effects:         effects,
		}
		doc, err := buildGWExecuteDocWithMode(dep, atk, units, seeds, snap, nil, true, view.Guild.Name)
		if err != nil {
			return nil, err
		}
		c.Decoded["help_sp"] = helpSP
		c.Decoded["pray_pct"] = prayPct
		c.Decoded["defense_count"] = len(defense)
		return cn35wire.MarshalJSON(doc)
	})
}

// gwSelfBattleStartHandler /guilds/self_battle_start：演习开战确认（零 BP 消耗，幂等成功）。
func gwSelfBattleStartHandler(dep Deps) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		snap, err := dep.Accounts.Snapshot(req.UserID)
		if err != nil {
			return nil, err
		}
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": "guild_self_battle_start",
			"guild_id": req.Query.Get("guild_id"), "difficulty_id": req.Query.Get("difficulty_id"),
		}
		return cn35wire.MarshalJSON(map[string]any{
			"status": "success",
			"data":   map[string]any{"user": snap.User},
		})
	})
}

// gwSelfBattleResultHandler /guilds/self_battle_result：演习胜利结算（零 GP/奖励污染，回 GuildDeck）。
func gwSelfBattleResultHandler(dep Deps) httpapi.Handler {
	return gameHandler(dep, func(c *httpapi.Ctx, req *cn35wire.GameRequest) ([]byte, error) {
		snap, err := dep.Accounts.Snapshot(req.UserID)
		if err != nil {
			return nil, err
		}
		c.Decoded = map[string]any{
			"cn35": true, "uid": req.UserID, "endpoint": "guild_self_battle_result",
			"guild_id": req.Query.Get("guild_id"), "difficulty_id": req.Query.Get("difficulty_id"),
			"time": req.Query.Get("time"), "mc": req.Query.Get("mc"),
		}
		return cn35wire.MarshalJSON(map[string]any{
			"status": "success",
			"data": map[string]any{
				"user":     snap.User,
				"messages": gwBattleMessagesDoc(),
			},
			"total_gp":          0,
			"party_event":       nil,
			"next_page_message": "name=GuildDeck&base=Common/Pages/GuildDeck",
			"spend_time":        int(queryFloat(req.Query, "time")),
		})
	})
}

// registerGuildBattleRoutes 会战战斗链路由（help/pray/execute/付点/结算/原路径别名/演习）。
//
// 原路径兼容（GUILDCLOSE350/GC-05）：/battles/bp_use 与 /battles/attack 是原服
// 录包里的精确 POST 路径（contract.json 的 method=POST）；注册用 GET 走
// guildRegister 的 GET+POST 双注册约定（客户端整串回发 execute 下发的 URL）。
// 二者与 /battles/use_ap、/battles/result **共用同一处理器**，不另造第二套
// 扣点/结算或幂等逻辑。
func registerGuildBattleRoutes(reg guildRegister, dep Deps) {
	reg(http.MethodGet, "/battles/help", "会战应援", gwHelpPrayHandler(dep, "help"))
	reg(http.MethodGet, "/battles/pray", "会战祈祷", gwHelpPrayHandler(dep, "pray"))
	reg(http.MethodGet, "/battles/guild_quest_execute.json", "会战出战建档", gwExecuteHandler(dep))
	reg(http.MethodGet, "/battles/use_ap", "会战 BP 付点（幂等）", gwUseAPHandler(dep, "battles_use_ap"))
	reg(http.MethodGet, "/battles/bp_use", "原服 BP 付点（=/battles/use_ap 同事务）", gwUseAPHandler(dep, "battles_bp_use"))
	reg(http.MethodGet, "/battles/result", "会战胜利结算", gwResultHandler(dep, "battles_result"))
	reg(http.MethodGet, "/battles/attack", "原服胜利上报（=/battles/result 同事务）", gwResultHandler(dep, "battles_attack"))
	reg(http.MethodGet, "/battles/lose", "会战败北上报", gwLoseHandler(dep))
	reg(http.MethodGet, "/guilds/guild_quest_execute.json", "公会战演习出战建档", gwSelfBattleExecuteHandler(dep))
	reg(http.MethodGet, "/guilds/self_battle_start", "公会战演习开战确认（零BP）", gwSelfBattleStartHandler(dep))
	reg(http.MethodGet, "/guilds/self_battle_result", "公会战演习胜利结算（零GP）", gwSelfBattleResultHandler(dep))
}
