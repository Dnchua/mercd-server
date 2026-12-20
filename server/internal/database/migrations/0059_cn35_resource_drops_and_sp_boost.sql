-- 0059_cn35_resource_drops_and_sp_boost.sql：
--   1. 常驻素材本（stage 900，mat_{fire,aqua,wind,light,dark}_{1..4}）掉落期望上调至原基线 2.5–2.8 倍；
--   2. 常驻金币本（stage 901，gold_{1..4}）金币产出上调至原基线 3 倍（500/2000/6000/15000 → 1500/6000/18000/45000）；
--   3. 资源副本草稿开局 SP（initial_power）同步提升至 25000（与战斗执行层保底一致，满足开局满士气）。
-- 注：已发布存量库由 cn35app 启动钩子 migrate-0059 经 UpgradeActiveResourceDropsAndSP 一次性升级并重发快照。

UPDATE cn35_resource_quest_drops
SET min_count = CASE substr(quest_key, -1)
        WHEN '1' THEN 5
        WHEN '2' THEN 8
        WHEN '3' THEN 10
        ELSE 15
    END,
    max_count = CASE substr(quest_key, -1)
        WHEN '1' THEN 8
        WHEN '2' THEN 10
        WHEN '3' THEN 15
        ELSE 20
    END
WHERE quest_key LIKE 'mat\_%\_%' ESCAPE '\' AND seq = 1 AND reward_type = 'item';

UPDATE cn35_resource_quest_drops
SET chance_bp = CASE substr(quest_key, -1)
        WHEN '1' THEN 6500
        ELSE 10000
    END,
    min_count = CASE substr(quest_key, -1)
        WHEN '1' THEN 1
        WHEN '2' THEN 2
        WHEN '3' THEN 5
        ELSE 8
    END,
    max_count = CASE substr(quest_key, -1)
        WHEN '1' THEN 1
        WHEN '2' THEN 3
        WHEN '3' THEN 8
        ELSE 10
    END
WHERE quest_key LIKE 'mat\_%\_%' ESCAPE '\' AND seq = 2 AND reward_type = 'item';

UPDATE cn35_resource_quest_drops
SET chance_bp = CASE substr(quest_key, -1)
        WHEN '2' THEN 2500
        WHEN '3' THEN 10000
        WHEN '4' THEN 10000
        ELSE chance_bp
    END,
    min_count = CASE substr(quest_key, -1)
        WHEN '4' THEN 3
        ELSE 1
    END,
    max_count = CASE substr(quest_key, -1)
        WHEN '4' THEN 5
        ELSE 1
    END
WHERE quest_key LIKE 'mat\_%\_%' ESCAPE '\' AND seq = 3 AND reward_type = 'item';

UPDATE cn35_resource_quest_drops
SET min_count = CASE quest_key
        WHEN 'gold_1' THEN 1500
        WHEN 'gold_2' THEN 6000
        WHEN 'gold_3' THEN 18000
        WHEN 'gold_4' THEN 45000
        ELSE min_count
    END,
    max_count = CASE quest_key
        WHEN 'gold_1' THEN 1500
        WHEN 'gold_2' THEN 6000
        WHEN 'gold_3' THEN 18000
        WHEN 'gold_4' THEN 45000
        ELSE max_count
    END
WHERE quest_key IN ('gold_1', 'gold_2', 'gold_3', 'gold_4')
  AND seq = 1 AND reward_type = 'gacha_point';

UPDATE cn35_resource_quest_drafts
SET initial_power = 25000,
    updated_at = '2026-12-06T00:00:00Z'
WHERE initial_power < 25000;
