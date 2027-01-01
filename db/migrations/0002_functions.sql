-- 0002_functions.sql · 多步写入收进 SQL 函数（PostgreSQL / EdgeOne Makers）
--
-- 为什么必须有这一层：Makers PostgreSQL 的 Data API 是「单次请求单语句、无跨请求事务」。
-- 「一批文章入库 + 标签关联 + 源健康 + 轮次收尾」这类多步写，必须整段跑在一个函数体内，
-- 否则中途失败会留下半截数据。
--
-- 调用方式（Go 侧 / 任意语言）——实测口径：PostgREST 的 rpc 按「命名参数」匹配，
-- 请求体是「参数名 → 值」的对象，不是裸参数值：
--   POST {MY_PG_URL}/rpc/ingest_batch         body = {"payload": {"articles": [...]}}
--   POST {MY_PG_URL}/rpc/claim_next_round     body = {"p_stale_seconds": 900, "p_new_id": "..."}
--   POST {MY_PG_URL}/rpc/finish_crawl_round   body = {"p_run_id": "...", "p_result": {...}}
--   POST {MY_PG_URL}/rpc/prune_articles       body = {"p_keep_days": 365}
-- 若把裸值当初级 JSON 传（如 {"articles": []}），会报 “function xxx() does not exist”（42883）。
-- 鉴权头：仅服务端可用的私钥（secret key），不放浏览器。
--
-- 全部 create or replace，幂等。

-- ---------------------------------------------------------------- 批量入库
create or replace function ingest_batch(payload jsonb)
returns jsonb
language plpgsql
as $$
declare
    rec        jsonb;
    v_id       text;
    v_tags     jsonb;
    v_inserted integer := 0;
    v_skipped  integer := 0;
    v_affected integer := 0;
    v_now      bigint  := extract(epoch from now())::bigint;
begin
    if jsonb_typeof(coalesce(payload -> 'articles', 'null'::jsonb)) is distinct from 'array' then
        raise exception 'ingest_batch: payload.articles 必须是数组';
    end if;

    for rec in select * from jsonb_array_elements(payload -> 'articles')
    loop
        -- 必填校验：缺 url / normalized_url / title / source_id 直接计跳过，不整批失败
        if nullif(rec ->> 'source_id', '') is null
           or nullif(rec ->> 'url', '') is null
           or nullif(rec ->> 'normalized_url', '') is null
           or nullif(rec ->> 'title', '') is null then
            v_skipped := v_skipped + 1;
            continue;
        end if;

        -- 源不存在时跳过（FK 会整函数回滚，这里提前挡掉）
        if not exists (select 1 from sources where id = rec ->> 'source_id') then
            v_skipped := v_skipped + 1;
            continue;
        end if;

        v_id := coalesce(nullif(rec ->> 'id', ''), gen_random_uuid()::text);

        v_tags := case
                    when jsonb_typeof(coalesce(rec -> 'tags', 'null'::jsonb)) = 'array'
                        then rec -> 'tags'
                    else '[]'::jsonb
                  end;

        -- 去重口径不变：guid 非空时唯一，normalized_url 兜底唯一
        insert into articles (id, source_id, guid, url, normalized_url,
                              title, author, published_at, summary, first_seen_at)
        values (v_id,
                rec ->> 'source_id',
                nullif(rec ->> 'guid', ''),
                rec ->> 'url',
                rec ->> 'normalized_url',
                rec ->> 'title',
                nullif(rec ->> 'author', ''),
                coalesce((rec ->> 'published_at')::bigint, v_now),
                rec ->> 'summary',
                coalesce((rec ->> 'first_seen_at')::bigint, v_now))
        on conflict do nothing;

        get diagnostics v_affected = row_count;

        if v_affected > 0 then
            v_inserted := v_inserted + 1;

            -- 先落 tag 字典，再落关联（FK 顺序）
            insert into tags (tag)
            select t from jsonb_array_elements_text(v_tags) as t
            on conflict do nothing;

            insert into article_tags (article_id, tag)
            select v_id, t from jsonb_array_elements_text(v_tags) as t
            on conflict do nothing;
        else
            v_skipped := v_skipped + 1;
        end if;
    end loop;

    return jsonb_build_object('ok', true, 'inserted', v_inserted, 'skipped', v_skipped);
end;
$$;

-- ------------------------------------------------------- 取/建当前抓取轮次
-- 防重入：全局只允许一条 running（见 0001 的 idx_crawl_runs_single_running）。
-- 续跑：有未过期的 running 就直接复用它的 cursor；过期则判 deadline_exceeded 再开新轮。
create or replace function claim_next_round(p_stale_seconds integer default 900,
                                            p_new_id text default null)
returns jsonb
language plpgsql
as $$
declare
    v_run   crawl_runs;
    v_id    text := coalesce(nullif(p_new_id, ''), gen_random_uuid()::text);
    v_now   bigint := extract(epoch from now())::bigint;
begin
    select * into v_run from crawl_runs where status = 'running' order by started_at limit 1;

    if found then
        if v_now - v_run.started_at <= coalesce(p_stale_seconds, 900) then
            return jsonb_build_object('ok', true, 'reused', true, 'run_id', v_run.id,
                                      'cursor', v_run.cursor, 'started_at', v_run.started_at);
        end if;

        update crawl_runs
           set status = 'deadline_exceeded', finished_at = v_now
         where id = v_run.id;
    end if;

    begin
        insert into crawl_runs (id, started_at, status, cursor)
        values (v_id, v_now, 'running', null);
    exception
        when unique_violation then
            -- 并发 tick 抢先建了轮次：按「复用」返回它，不动数据
            select * into v_run from crawl_runs where status = 'running' order by started_at limit 1;
            return jsonb_build_object('ok', true, 'reused', true, 'run_id', v_run.id,
                                      'cursor', v_run.cursor, 'started_at', v_run.started_at);
    end;

    return jsonb_build_object('ok', true, 'reused', false, 'run_id', v_id,
                              'cursor', null, 'started_at', v_now);
end;
$$;

-- ------------------------------------------------------- 收尾轮次 + 源健康
-- p_result 形如：
-- {
--   "status": "completed|deadline_exceeded|failed",
--   "cursor": "source-id-or-null",
--   "sources_due": 120, "sources_ok": 118, "sources_failed": 2,
--   "error_summary": "…",
--   "sources": [{"id": "src_1", "ok": true},
--               {"id": "src_2", "ok": false, "reason": "timeout"}]
-- }
create or replace function finish_crawl_round(p_run_id text, p_result jsonb)
returns jsonb
language plpgsql
as $$
declare
    rec    jsonb;
    v_now  bigint := extract(epoch from now())::bigint;
    v_ok   integer := 0;
    v_bad  integer := 0;
begin
    update crawl_runs
       set finished_at    = case when coalesce(p_result ->> 'status', 'completed') = 'completed'
                                 then v_now else null end,
           status         = coalesce(p_result ->> 'status', 'completed'),
           cursor         = p_result ->> 'cursor',
           sources_due    = coalesce((p_result ->> 'sources_due')::integer, sources_due),
           sources_ok     = coalesce((p_result ->> 'sources_ok')::integer, sources_ok),
           sources_failed = coalesce((p_result ->> 'sources_failed')::integer, sources_failed),
           error_summary  = p_result ->> 'error_summary'
     where id = p_run_id;

    for rec in select * from jsonb_array_elements(coalesce(p_result -> 'sources', '[]'::jsonb))
    loop
        if coalesce((rec ->> 'ok')::boolean, false) then
            update sources
               set status               = 'normal',
                   consecutive_failures = 0,
                   last_success_at      = v_now,
                   last_checked_at      = v_now,
                   last_failure_reason  = null
             where id = rec ->> 'id';
            v_ok := v_ok + 1;
        else
            -- 连续失败 5 次转 abnormal（与 F-07 口径一致）
            update sources
               set consecutive_failures = consecutive_failures + 1,
                   last_checked_at      = v_now,
                   last_failure_reason  = rec ->> 'reason',
                   status               = case when consecutive_failures + 1 >= 5
                                               then 'abnormal' else status end
             where id = rec ->> 'id';
            v_bad := v_bad + 1;
        end if;
    end loop;

    return jsonb_build_object('ok', true, 'run_id', p_run_id,
                              'sources_ok', v_ok, 'sources_failed', v_bad);
end;
$$;

-- ------------------------------------------------------------- 保留期清理
-- 个人站不需要无限历史；按发布日期裁掉老文章（默认 365 天）。
create or replace function prune_articles(p_keep_days integer default 365)
returns jsonb
language plpgsql
as $$
declare
    v_deleted integer := 0;
begin
    -- 注意：必须先转 bigint 再乘。integer * 86400 在 keep_days > 24855 时溢出（实测 22003）。
    delete from articles
     where published_at < extract(epoch from now())::bigint
                          - coalesce(p_keep_days, 365)::bigint * 86400;

    get diagnostics v_deleted = row_count;
    return jsonb_build_object('ok', true, 'deleted', v_deleted);
end;
$$;

-- 若平台以独立角色访问 Data API，需要显式授权（角色名以平台实际为准，按需打开）：
-- grant execute on function ingest_batch(jsonb)                to anon, authenticated, service_role;
-- grant execute on function claim_next_round(integer, text)    to anon, authenticated, service_role;
-- grant execute on function finish_crawl_round(text, jsonb)    to anon, authenticated, service_role;
-- grant execute on function prune_articles(integer)            to anon, authenticated, service_role;
--
-- 新建函数后 PostgREST 的 schema cache 需要刷新；平台侧一般随部署刷新，
-- 若 rpc 报 404，重新部署或等缓存过期即可。
