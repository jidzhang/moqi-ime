-- moqi-prebuild: 英文词间自动空格（2026-11-30, A 档中英混输）
-- 开关：schema switches 的 en_spacer（不设 reset，经 switcher save_options
-- 持久保存；默认关，关闭时本过滤器原样直通，中文链路零影响）。
-- 逻辑沿用上游 en_spacer.lua：仅当"上一次提交是纯英文词"且"当前候选是
-- 纯英文词"时，给候选补前导空格（hello<空格>world → 提交 "hello world"）。
-- 中英边界不补——用户定调（2026-11-30）：中文一般不加空格，只有英文连打
-- 有此诉求。
local F = {}

function F.func(input, env)
    local ctx = env.engine.context
    if not ctx:get_option("en_spacer") then
        for cand in input:iter() do
            yield(cand)
        end
        return
    end
    local latest_text = ctx.commit_history:latest_text()
    for cand in input:iter() do
        local finalCand = cand
        if cand.text:match('^[%a\']+[%a\']*$') and latest_text and #latest_text > 0 and
            latest_text:find('^ ?[%a\']+[%a\']*$') then
            finalCand = cand:to_shadow_candidate('moqi_en_spacer',
                cand.text:gsub('(%a+\'?%a*)', ' %1'), cand.comment)
        end
        yield(finalCand)
    end
end

return F
