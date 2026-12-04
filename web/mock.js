// Demo data for index.html?mock=1, shaped like the API in docs/DESIGN.md. It
// lets the page be opened without the service; nothing here is a real result.
(function () {
  'use strict';
  if (!/[?&]mock=1(&|$)/.test(location.search)) return;

  var now = Math.floor(Date.now() / 1000);
  function result(status, reason, detail, extra) {
    var base = {
      status: status, reason: reason || '', detail: detail || '', consecutive_failures: 0,
      last_run_at: now - 240, last_pass_at: status === 'pass' ? now - 240 : now - 7200, last_run_id: '',
      first_token_ms: 640, first_text_ms: 1180, total_ms: 3900, max_gap_ms: 310,
      input_tokens: 24, output_tokens: 182, cache_read_tokens: 0, cache_write_tokens: 0
    };
    Object.keys(extra || {}).forEach(function (key) { base[key] = extra[key]; });
    return base;
  }
  function row(id, name, model, upstream, status, runs, passed, p50, p95, speed, kinds) {
    var failed = [];
    Object.keys(kinds).forEach(function (kind) {
      kinds[kind].last_run_id = 'r_' + id + '_' + model + '_' + kind;
      if (kinds[kind].status === 'fail') failed.push(kind);
    });
    // Each demo channel answers from one platform, but the relay answers
    // Sonnet from two.
    var shares = [];
    if (runs) {
      var main = { aws: 'bedrock', vertex: 'vertex', relay: 'anthropic' }[id.split('-')[0]] || 'other';
      var second = id === 'relay-b' && model === 'claude-sonnet-4-6' ? Math.round(runs * 0.15) : 0;
      shares.push({ origin: main, runs: runs - second, last_run_at: now - 120 });
      if (second) shares.push({ origin: 'bedrock', runs: second, last_run_at: now - 5400 });
    }
    return {
      channel_id: id, channel_name: name, model: model, upstream_model: upstream || model, status: status,
      runs: runs, runs_passed: passed, first_text_p50_ms: p50, first_text_p95_ms: p95, output_speed: speed,
      failed_kinds: failed, kinds: kinds,
      origin: shares.length > 1 ? 'mixed' : (shares[0] ? shares[0].origin : ''), origins: shares
    };
  }
  var ok = function () { return result('pass'); };

  var models = [
    {
      model: 'claude-sonnet-4-6', status: 'fail', channels: 3, passed: 1, failed: 1, inconclusive: 1, pending: 0,
      runs: 1392, runs_passed: 1304, first_text_p50_ms: 1240, first_text_p95_ms: 3380, output_speed: 116.4,
      rows: [
        row('relay-b', '中转 B', 'claude-sonnet-4-6', '', 'fail', 512, 428, 2100, 12400, 71.3, {
          liveness: ok(),
          stream: result('fail', 'slow_first_token', 'first text after 12400ms, limit 10000ms', { consecutive_failures: 3, first_text_ms: 12400, total_ms: 15800 }),
          authenticity: result('fail', 'input_tokens_inflated', 'the fixed prompt counted 531 input tokens, expected 119', { consecutive_failures: 1, input_tokens: 531, last_pass_at: 0 }),
          cache: ok()
        }),
        row('vertex-east', 'Vertex 东区', 'claude-sonnet-4-6', 'claude-sonnet-4-6@20260101', 'inconclusive', 400, 398, 1180, 2900, 121.0, {
          stream: ok(),
          authenticity: result('inconclusive', 'refused', 'the model declined the probe prompt', { last_pass_at: now - 90000 }),
          cache: ok()
        }),
        row('aws-main', 'AWS 主账号', 'claude-sonnet-4-6', 'us.anthropic.claude-sonnet-4-6-v1:0', 'pass', 480, 478, 1150, 2600, 124.8, {
          stream: ok(), authenticity: ok(), cache: ok()
        })
      ]
    },
    {
      model: 'claude-haiku-4-5', status: 'pass', channels: 2, passed: 2, failed: 0, inconclusive: 0, pending: 0,
      runs: 1056, runs_passed: 1056, first_text_p50_ms: 520, first_text_p95_ms: 940, output_speed: 188.2,
      rows: [
        row('aws-main', 'AWS 主账号', 'claude-haiku-4-5', 'us.anthropic.claude-haiku-4-5-v1:0', 'pass', 528, 528, 510, 900, 190.1, {
          liveness: ok(), stream: ok(), authenticity: ok(), cache: ok()
        }),
        row('vertex-east', 'Vertex 东区', 'claude-haiku-4-5', '', 'pass', 528, 528, 540, 980, 186.0, {
          liveness: ok(), stream: ok(), authenticity: ok(), cache: ok()
        })
      ]
    },
    {
      model: 'claude-opus-5', status: 'pending', channels: 1, passed: 0, failed: 0, inconclusive: 0, pending: 1,
      runs: 0, runs_passed: 0, first_text_p50_ms: 0, first_text_p95_ms: 0, output_speed: 0,
      rows: [row('aws-main', 'AWS 主账号', 'claude-opus-5', 'us.anthropic.claude-opus-5-v1:0', 'pending', 0, 0, 0, 0, 0, {})]
    }
  ];

  // The demo rows grouped by supplier, the way the service groups them: the
  // same rows, counted by status, with what needs attention first. The
  // timing of a supplier is taken from its rows here; the service computes
  // it from the samples.
  function suppliersOf(list) {
    var rank = { fail: 0, inconclusive: 1, pass: 2, pending: 3 };
    var byId = {};
    var order = [];
    list.forEach(function (model) {
      model.rows.forEach(function (r) {
        var s = byId[r.channel_id];
        if (!s) {
          s = byId[r.channel_id] = {
            channel_id: r.channel_id, channel_name: r.channel_name, status: 'pending',
            models: 0, passed: 0, failed: 0, inconclusive: 0, pending: 0,
            runs: 0, runs_passed: 0, first_text_p50_ms: 0, first_text_p95_ms: 0, output_speed: 0, rows: []
          };
          order.push(s);
        }
        s.rows.push(r);
        s.models++;
        s[r.status === 'pass' ? 'passed' : r.status === 'fail' ? 'failed' : r.status === 'inconclusive' ? 'inconclusive' : 'pending']++;
        s.runs += r.runs;
        s.runs_passed += r.runs_passed;
        s.first_text_p50_ms = Math.max(s.first_text_p50_ms, r.first_text_p50_ms);
        s.first_text_p95_ms = Math.max(s.first_text_p95_ms, r.first_text_p95_ms);
        s.output_speed = s.output_speed ? Math.min(s.output_speed, r.output_speed || s.output_speed) : r.output_speed;
      });
    });
    order.forEach(function (s) {
      s.status = s.failed ? 'fail' : s.inconclusive ? 'inconclusive' : s.passed ? 'pass' : 'pending';
      s.rows.sort(function (a, b) { return rank[a.status] - rank[b.status] || (a.model < b.model ? -1 : 1); });
    });
    return order.sort(function (a, b) { return rank[a.status] - rank[b.status] || (a.channel_id < b.channel_id ? -1 : 1); });
  }

  function findRun(runId) {
    for (var m = 0; m < models.length; m++) {
      for (var r = 0; r < models[m].rows.length; r++) {
        var found = models[m].rows[r];
        for (var kind in found.kinds) {
          if (found.kinds[kind].last_run_id === runId) return { row: found, kind: kind, result: found.kinds[kind] };
        }
      }
    }
    return null;
  }

  var streamBody = 'event: message_start\ndata: {"type":"message_start","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":24,"output_tokens":1}}}\n\n'
    + 'event: content_block_delta\ndata: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"1\\n2\\n3\\n"}}\n\n'
    + 'event: message_delta\ndata: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":182}}\n\n'
    + 'event: message_stop\ndata: {"type":"message_stop"}\n\n';

  function request(step, status, error, body) {
    return {
      step: step, request_id: 'q_5f1c09ab27d4e8' + step, upstream_request_id: status ? 'req_011CZx7mock' + step : '',
      status_code: status, error_message: error || '',
      first_token_ms: status === 200 ? 640 : 0, first_text_ms: status === 200 ? 1180 : 0, total_ms: 3900, max_gap_ms: status === 200 ? 310 : 0,
      input_tokens: status === 200 ? 119 : 0, output_tokens: status === 200 ? 182 : 0, cache_read_tokens: 0, cache_write_tokens: 0,
      request_body: JSON.stringify(body),
      response_body: status === 200 ? streamBody : '{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid `signature` in `thinking` block"}}'
    };
  }

  function channel(id, name, baseURL, auth, hint, models, extra) {
    var view = {
      id: id, name: name, base_url: baseURL, auth: auth, anthropic_version: '2023-06-01',
      key_set: true, key_hint: hint, key_unreadable: false, header_names: [], models: models,
      cache: true, signature_check: false, disabled: false, created_at: now - 864000, updated_at: now - 7200
    };
    Object.keys(extra || {}).forEach(function (key) { view[key] = extra[key]; });
    return view;
  }

  var defaultSettings = {
    probe: {
      liveness_interval_seconds: 180, stream_interval_seconds: 1800, authenticity_interval_seconds: 86400,
      recall_interval_seconds: 86400, cache_interval_seconds: 86400, retry_interval_seconds: 1800,
      concurrency: 4, slow_first_token_ms: 10000, stall_gap_ms: 3000, request_timeout_seconds: 180
    },
    alert: { alert_threshold: 2, alert_cooldown_minutes: 60, language: 'zh', dingtalk_webhook_set: false, dingtalk_webhook_hint: '', dingtalk_secret_set: false },
    retention_days: 14
  };
  var interval = function (min) { return { min: min, max: 31536000, zero_off: true }; };

  window.CP_MOCK = {
    settings: {
      probe: Object.assign({}, defaultSettings.probe, { recall_interval_seconds: 0 }),
      alert: { alert_threshold: 3, alert_cooldown_minutes: 60, language: 'zh', dingtalk_webhook_set: true, dingtalk_webhook_hint: '…7a41', dingtalk_secret_set: true },
      retention_days: 14,
      limits: {
        liveness_interval_seconds: interval(60), stream_interval_seconds: interval(120), authenticity_interval_seconds: interval(600),
        recall_interval_seconds: interval(600), cache_interval_seconds: interval(600),
        retry_interval_seconds: { min: 60, max: 86400, zero_off: false }, concurrency: { min: 1, max: 32, zero_off: false },
        slow_first_token_ms: { min: 1000, max: 600000, zero_off: false }, stall_gap_ms: { min: 500, max: 600000, zero_off: false },
        request_timeout_seconds: { min: 30, max: 600, zero_off: false }, alert_threshold: { min: 1, max: 1000, zero_off: false },
        alert_cooldown_minutes: { min: 0, max: 43200, zero_off: false }, retention_days: { min: 1, max: 3650, zero_off: false }
      },
      defaults: defaultSettings,
      fixed: { listen: ':8787', database_path: 'data/channel-probe.db', encryption_secret_set: false },
      secrets_unreadable: false,
      updated_at: now - 5400
    },
    tokens: [
      { id: 'tok_demo1', name: '办公室大屏', role: 'viewer', hint: 'cp_9fKd…x2Qa', created_at: now - 864000, created_by: 'config', expires_at: 0, last_used_at: now - 40, revoked_at: 0, state: 'active', current: false },
      { id: 'tok_demo2', name: '运维值班', role: 'admin', hint: 'cp_Lm3v…7pRe', created_at: now - 432000, created_by: 'config', expires_at: now + 6912000, last_used_at: now - 7200, revoked_at: 0, state: 'active', current: false },
      { id: 'tok_demo3', name: '外包同事', role: 'viewer', hint: 'cp_Tz8w…k0Ns', created_at: now - 2592000, created_by: '运维值班', expires_at: now - 86400, last_used_at: now - 172800, revoked_at: 0, state: 'expired', current: false },
      { id: 'tok_demo4', name: '旧监控系统', role: 'viewer', hint: 'cp_Qa1b…e5Wd', created_at: now - 5184000, created_by: 'config', expires_at: 0, last_used_at: now - 1296000, revoked_at: now - 604800, state: 'revoked', current: false }
    ],
    queued: 11,
    channels: [
      channel('aws-main', 'AWS 主账号', 'https://bedrock-gateway.example.com', 'x-api-key', '…k3Qa', [
        { name: 'claude-sonnet-4-6', upstream: 'us.anthropic.claude-sonnet-4-6-v1:0' },
        { name: 'claude-haiku-4-5', upstream: 'us.anthropic.claude-haiku-4-5-v1:0' },
        { name: 'claude-opus-5', upstream: 'us.anthropic.claude-opus-5-v1:0' }
      ], { signature_check: true }),
      channel('vertex-east', 'Vertex 东区', 'https://vertex-gateway.example.com', 'bearer', '…9fLm', [
        { name: 'claude-sonnet-4-6', upstream: 'claude-sonnet-4-6@20260101' },
        { name: 'claude-haiku-4-5', upstream: '' }
      ]),
      channel('relay-b', '中转 B', 'https://relay-b.example.com', 'bearer', '…7xPw', [
        { name: 'claude-sonnet-4-6', upstream: '' }
      ], { cache: false, header_names: ['X-Tenant'] }),
      channel('relay-old', '旧中转', 'https://old-relay.example.com', 'bearer', '…2bNc', [
        { name: 'claude-sonnet-4-6', upstream: '' }
      ], { disabled: true, updated_at: now - 400000 })
    ],
    board: function (hours) {
      return { generated_at: now, window_hours: hours, kinds: ['liveness', 'stream', 'authenticity', 'recall', 'cache'], off_kinds: ['recall'], models: models, suppliers: suppliersOf(models) };
    },
    run: function (runId) {
      var found = findRun(runId);
      if (!found) return null;
      var result = found.result;
      var run = {
        run_id: runId, run_at: result.last_run_at, channel_id: found.row.channel_id, channel_name: found.row.channel_name,
        model: found.row.model, upstream_model: found.row.upstream_model, kind: found.kind,
        status: result.status, reason: result.reason, detail: result.detail,
        origin: found.row.origins.length ? found.row.origins[0].origin : '',
        first_token_ms: result.first_token_ms, first_text_ms: result.first_text_ms, total_ms: result.total_ms, max_gap_ms: result.max_gap_ms,
        input_tokens: result.input_tokens, output_tokens: result.output_tokens,
        cache_read_tokens: result.cache_read_tokens, cache_write_tokens: result.cache_write_tokens,
        checks: [], requests: []
      };
      var prompt = { model: found.row.upstream_model, max_tokens: 2000, stream: true, messages: [{ role: 'user', content: 'Count from 1 to 60. Put each number on its own line and write nothing else.' }] };
      if (found.kind === 'authenticity') {
        // A run of several steps: the question, then two signature replays.
        run.checks = [
          { name: 'reply', step: 1, status: 'pass', expected: 'status 200, text, stream ended', actual: 'status 200, text, stream ended' },
          { name: 'model', step: 1, status: 'pass', expected: found.row.upstream_model, actual: 'claude-sonnet-4-6' },
          { name: 'input_tokens', step: 1, status: result.reason === 'input_tokens_inflated' ? 'fail' : 'pass', expected: '<= 127', actual: String(result.input_tokens) },
          { name: 'answer', step: 1, status: 'pass', expected: '157', actual: 'The sum is 157' },
          { name: 'forged_signature', step: 2, status: 'pass', expected: 'status 400 naming the signature', actual: 'status 400 naming the signature' },
          { name: 'valid_signature', step: 3, status: 'skipped', expected: 'status 200', actual: 'not run on this channel' }
        ];
        run.requests = [request(1, 200, '', prompt), request(2, 400, 'invalid_request_error: messages.1.content.0: Invalid `signature` in `thinking` block', prompt), request(3, 200, '', prompt)];
      } else {
        run.checks = [
          { name: 'reply', step: 1, status: 'pass', expected: 'status 200, text, stream ended', actual: 'status 200, text, stream ended' },
          { name: 'first_text', step: 1, status: result.status === 'fail' ? 'fail' : 'pass', expected: '<= 10000 ms', actual: result.first_text_ms + ' ms' },
          { name: 'max_gap', step: 1, status: 'pass', expected: '<= 3000 ms', actual: result.max_gap_ms + ' ms' }
        ];
        run.requests = [request(1, 200, '', prompt)];
      }
      return run;
    }
  };
})();
