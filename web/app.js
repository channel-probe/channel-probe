// The probe board. Data comes from the API in docs/DESIGN.md; every text from
// the API goes into the page through textContent, never as HTML.
(function () {
  'use strict';

  var I18N = window.CP_I18N;
  var MOCK = /[?&]mock=1(&|$)/.test(location.search);
  var REFRESH_MS = 60000;
  var store = {
    get: function (key) { try { return localStorage.getItem(key); } catch (e) { return null; } },
    set: function (key, value) { try { localStorage.setItem(key, value); } catch (e) { /* private mode */ } },
    del: function (key) { try { localStorage.removeItem(key); } catch (e) { /* private mode */ } }
  };
  var state = {
    lang: store.get('cp.lang') || (/^zh/i.test(navigator.language || '') ? 'zh' : 'en'),
    token: store.get('cp.token') || '',
    hours: store.get('cp.hours') === '168' ? 168 : 24,
    // How the board is grouped: by model, or by supplier (channel).
    group: store.get('cp.group') === 'supplier' ? 'supplier' : 'model',
    view: ['channels', 'settings', 'tokens'].indexOf(store.get('cp.view')) >= 0 ? store.get('cp.view') : 'board',
    board: null,
    loadedAt: 0,
    error: '',
    loading: false,
    // Who is signed in: { name, role, root }, from GET /api/me.
    me: null,
    timer: 0,
    // Which model sections the viewer opened or closed by hand.
    open: {}
  };
  if (!I18N[state.lang]) state.lang = 'zh';

  function $(id) { return document.getElementById(id); }

  // ---- text ---------------------------------------------------------------
  function t(key, vars) {
    var ui = I18N[state.lang].ui;
    // A language with a singular form keeps it under "<key>.one".
    var text = vars && vars.n === 1 && ui[key + '.one'] != null ? ui[key + '.one'] : ui[key];
    if (text == null) text = I18N.zh.ui[key];
    if (text == null) return key;
    return text.replace(/\{(\w+)\}/g, function (all, name) {
      return vars && vars[name] != null ? String(vars[name]) : all;
    });
  }
  // label names a code of the API (kinds, reasons, checks, status); an unknown
  // code is shown as it is.
  function label(table, code) {
    var names = I18N[state.lang][table] || {};
    return names[code] != null ? names[code] : String(code == null ? '' : code);
  }

  // ---- DOM ----------------------------------------------------------------
  // el builds an element. Children are nodes or plain text; text is always
  // added as a text node.
  function el(tag, attrs) {
    var node = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (name) {
        var value = attrs[name];
        if (value == null || value === false) return;
        if (name === 'class') node.className = value;
        else if (name === 'text') node.textContent = value;
        else if (name.slice(0, 2) === 'on') node.addEventListener(name.slice(2), value);
        else node.setAttribute(name, value === true ? '' : value);
      });
    }
    for (var i = 2; i < arguments.length; i++) append(node, arguments[i]);
    return node;
  }
  function append(node, child) {
    if (child == null || child === false) return;
    if (Array.isArray(child)) { child.forEach(function (c) { append(node, c); }); return; }
    node.appendChild(typeof child === 'object' ? child : document.createTextNode(String(child)));
  }
  function clear(node) { while (node.firstChild) node.removeChild(node.firstChild); }

  function toast(message, isError) {
    var node = el('div', { class: 'toast' + (isError ? ' toast-error' : ''), role: 'status', text: message });
    $('toasts').appendChild(node);
    setTimeout(function () { node.remove(); }, isError ? 7000 : 3500);
  }

  // ---- formatting ---------------------------------------------------------
  function pad(n) { return n < 10 ? '0' + n : '' + n; }
  function clock(date) { return pad(date.getHours()) + ':' + pad(date.getMinutes()) + ':' + pad(date.getSeconds()); }
  function fullTime(seconds) {
    if (!seconds) return '—';
    var d = new Date(seconds * 1000);
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + clock(d);
  }
  function ago(seconds) {
    if (!seconds) return '—';
    var diff = Math.max(0, Math.floor(Date.now() / 1000) - seconds);
    if (diff < 60) return t('ago.now');
    if (diff < 3600) return t('ago.min', { n: Math.floor(diff / 60) });
    if (diff < 86400) return t('ago.hour', { n: Math.floor(diff / 3600) });
    return t('ago.day', { n: Math.floor(diff / 86400) });
  }
  function percent(passed, runs) {
    if (!runs) return '—';
    var value = passed * 100 / runs;
    return (value >= 99.95 || value === 0 ? value.toFixed(0) : value.toFixed(1)) + '%';
  }
  function ms(value) {
    if (!value) return '—';
    return value >= 1000 ? (value / 1000).toFixed(value >= 10000 ? 0 : 1) + 's' : value + 'ms';
  }
  function speed(value) { return value ? value.toFixed(value >= 100 ? 0 : 1) + ' ' + t('unit.speed') : '—'; }

  // ---- API ----------------------------------------------------------------
  function ApiError(message, status) { this.message = message; this.status = status; }

  function api(method, path, body) {
    if (MOCK) return mockApi(method, path);
    var options = { method: method, headers: { Authorization: 'Bearer ' + state.token }, cache: 'no-store' };
    if (body !== undefined) {
      options.headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(body);
    }
    return fetch(path, options).then(function (response) {
      return response.json().catch(function () { return null; }).then(function (payload) {
        if (response.status === 401) { showLogin(t('login.invalid')); throw new ApiError(t('login.invalid'), 401); }
        if (response.status === 403) throw new ApiError(t('err.forbidden'), 403);
        if (!response.ok || !payload || payload.success !== true) {
          throw new ApiError((payload && payload.message) || t('err.http', { status: response.status }), response.status);
        }
        return payload.data;
      });
    }, function () { throw new ApiError(t('err.network'), 0); });
  }

  function mockApi(method, path) {
    var mock = window.CP_MOCK;
    return new Promise(function (resolve, reject) {
      setTimeout(function () {
        if (!mock) return reject(new ApiError(t('mock.missing'), 0));
        if (path.indexOf('/api/board') === 0) return resolve(mock.board(state.hours));
        if (path.indexOf('/api/runs/') === 0) {
          var run = mock.run(decodeURIComponent(path.slice('/api/runs/'.length)));
          return run ? resolve(run) : reject(new ApiError('no such probe run', 404));
        }
        if (path === '/api/me') return resolve({ name: 'config', role: 'admin', root: true, token_id: '' });
        if (path === '/api/tokens' && method === 'GET') return resolve({ items: mock.tokens || [] });
        if (path.indexOf('/api/tokens') === 0) return reject(new ApiError(t('tk.mock.readonly'), 403));
        if (path === '/api/probe') return resolve({ queued: mock.queued });
        if (path === '/api/channels' && method === 'GET') return resolve({ items: mock.channels || [] });
        if (path.indexOf('/api/channels') === 0) return reject(new ApiError(t('ch.mock.readonly'), 403));
        if (path === '/api/settings' && method === 'GET') return resolve(mock.settings);
        if (path.indexOf('/api/settings') === 0) return reject(new ApiError(t('st.mock.readonly'), 403));
        reject(new ApiError('no such API', 404));
      }, 120);
    });
  }

  // ---- login --------------------------------------------------------------
  function showLogin(message) {
    stopTimer();
    state.me = null;
    state.token = '';
    store.del('cp.token');
    $('app').hidden = true;
    $('login').hidden = false;
    var error = $('login-error');
    error.hidden = !message;
    error.textContent = message || '';
    $('token-input').value = '';
    $('token-input').focus();
  }
  function isAdmin() { return !!state.me && state.me.role === 'admin'; }

  // What a token may see: the admin tabs and the probe button are drawn for
  // an admin only. The service refuses a viewer on those routes whatever the
  // page shows; this keeps a viewer from seeing buttons that would fail.
  function applyRole() {
    document.querySelectorAll('[data-admin]').forEach(function (node) { node.hidden = !isAdmin(); });
    var me = $('me');
    me.hidden = !state.me;
    clear(me);
    if (!state.me) return;
    me.title = state.me.root ? t('me.signed.root') : t('me.signed', { name: state.me.name });
    me.appendChild(el('span', { class: 'me-name', text: state.me.root ? t('me.root') : state.me.name }));
    me.appendChild(el('span', { class: 'badge ' + (isAdmin() ? 's-inconclusive' : 's-na'), text: t(isAdmin() ? 'me.admin' : 'me.viewer') }));
  }

  function showApp() {
    $('login').hidden = true;
    $('app').hidden = false;
    state.board = null;
    state.error = '';
    api('GET', '/api/me').then(function (me) {
      state.me = me;
    }, function (error) {
      if (error.status === 401) return null;
      // The board still works for whoever the token is; treat the token as a
      // viewer so nothing is offered that might be refused.
      state.me = { name: '', role: 'viewer', root: false };
    }).then(function () {
      if ($('app').hidden) return;
      applyRole();
      showView(state.view);
    });
  }

  // showView switches between the board, the channel management page and
  // the settings page. The board tools (window, probe now, refresh) only
  // make sense on the board.
  function showView(view) {
    state.view = ['channels', 'settings', 'tokens'].indexOf(view) >= 0 ? view : 'board';
    // A viewer has the board only, whatever page was open last.
    if (!isAdmin()) state.view = 'board';
    store.set('cp.view', state.view);
    var onBoard = state.view === 'board';
    $('main').hidden = !onBoard;
    $('channels').hidden = state.view !== 'channels';
    $('settings').hidden = state.view !== 'settings';
    $('tokens').hidden = state.view !== 'tokens';
    $('board-tools').hidden = !onBoard;
    document.querySelectorAll('[data-view]').forEach(function (node) {
      var active = node.getAttribute('data-view') === state.view;
      node.setAttribute('aria-current', active ? 'page' : 'false');
    });
    applyStaticText();
    if (onBoard) {
      render();
      load();
    } else {
      stopTimer();
      if (state.view === 'channels') window.CP_showChannels(true);
      else if (state.view === 'settings') window.CP_showSettings(true);
      else window.CP_showTokens(true);
    }
  }

  // ---- loading ------------------------------------------------------------
  function stopTimer() { clearTimeout(state.timer); state.timer = 0; }
  function schedule() {
    stopTimer();
    if (document.hidden || $('app').hidden || state.view !== 'board') return;
    state.timer = setTimeout(load, REFRESH_MS);
  }
  function load() {
    if (state.loading) return;
    state.loading = true;
    renderToolbar();
    api('GET', '/api/board?hours=' + state.hours).then(function (board) {
      state.board = board;
      state.loadedAt = Date.now();
      state.error = '';
    }, function (error) {
      if (error.status === 401) return;
      state.error = error.message;
    }).then(function () {
      state.loading = false;
      if ($('app').hidden) return;
      render();
      schedule();
    });
  }

  // ---- rendering ----------------------------------------------------------
  function applyStaticText() {
    document.documentElement.lang = state.lang === 'zh' ? 'zh-CN' : 'en';
    document.title = t('title');
    document.querySelectorAll('[data-i18n]').forEach(function (node) { node.textContent = t(node.getAttribute('data-i18n')); });
    document.querySelectorAll('[data-i18n-attr]').forEach(function (node) {
      node.getAttribute('data-i18n-attr').split(',').forEach(function (pair) {
        var parts = pair.split(':');
        node.setAttribute(parts[0].trim(), t(parts[1].trim()));
      });
    });
    document.querySelectorAll('[data-lang]').forEach(function (node) {
      node.setAttribute('aria-pressed', String(node.getAttribute('data-lang') === state.lang));
    });
    document.querySelectorAll('[data-hours]').forEach(function (node) {
      node.setAttribute('aria-pressed', String(Number(node.getAttribute('data-hours')) === state.hours));
    });
    document.querySelectorAll('[data-group]').forEach(function (node) {
      node.setAttribute('aria-pressed', String(node.getAttribute('data-group') === state.group));
    });
  }
  function renderToolbar() {
    $('refresh-btn').disabled = state.loading;
    $('refresh-btn').textContent = state.loading ? t('refreshing') : t('refresh');
    $('updated').textContent = state.loadedAt ? t('updated.at', { time: clock(new Date(state.loadedAt)) }) : '';
  }

  function badge(status, text) {
    return el('span', { class: 'badge s-' + status, text: text != null ? text : label('status', status) });
  }

  function tile(labelText, value, sub, extraClass) {
    return el('div', { class: 'tile' + (extraClass ? ' ' + extraClass : '') },
      el('div', { class: 'tile-label', text: labelText }),
      el('div', { class: 'tile-value', text: value }),
      el('div', { class: 'tile-sub', text: sub || ' ' }));
  }
  // The four figures above the cards. The first and third follow the
  // grouping, so they count what the cards below show; the number of rows
  // and the availability are the same either way.
  function renderTiles(board, kindOfGroup) {
    var groups = kindOfGroup.list(board);
    var bySupplier = state.group === 'supplier';
    var rows = 0, failing = 0, inconclusive = 0, allPass = 0, runs = 0, passed = 0;
    groups.forEach(function (group) {
      rows += kindOfGroup.size(group);
      runs += group.runs;
      passed += group.runs_passed;
      if (group.status === 'fail') failing++;
      else if (group.status === 'inconclusive') inconclusive++;
      else if (group.status === 'pass') allPass++;
    });
    return el('section', { class: 'tiles' },
      tile(t(bySupplier ? 'tile.suppliers' : 'tile.models'), groups.length, t(bySupplier ? 'tile.suppliers.sub' : 'tile.models.sub', { n: allPass })),
      tile(t('tile.rows'), rows),
      tile(t(bySupplier ? 'tile.failing.suppliers' : 'tile.failing'), failing, inconclusive ? t('tile.failing.sub', { n: inconclusive }) : '', failing ? 'tile-fail' : ''),
      tile(t('tile.avail'), percent(passed, runs), runs ? t('tile.avail.sub', { passed: passed, runs: runs }) : t('tile.avail.none')));
  }

  // What is wrong with one kind of a row, as a short line that opens the run.
  // One probe kind that did not pass, as a link to its run. The reason is not
  // part of it: kindProblems writes a reason once for the kinds that share it.
  function kindProblem(kind, result) {
    var parts = [label('kinds', kind)];
    if (result.status === 'fail' && result.consecutive_failures > 1) parts.push(t('consecutive', { n: result.consecutive_failures }));
    return el('button', {
      type: 'button', class: 'linkish', title: cellTitle(result),
      onclick: function () { window.CP_openRun(result.last_run_id); }
    }, parts.join(' · '));
  }

  // The kinds of a row that did not pass, put together by what went wrong, so
  // a reason several kinds share is written once after them. Groups and the
  // kinds in them keep the order of the board.
  function kindProblems(row, kinds) {
    var groups = [];
    kinds.forEach(function (kind) {
      var result = row.kinds[kind];
      var reason = result.reason || '';
      var group = groups.filter(function (g) { return g.reason === reason; })[0];
      if (!group) { group = { reason: reason, links: [] }; groups.push(group); }
      group.links.push(kindProblem(kind, result));
    });
    return groups.map(function (group) {
      return el('span', { class: 'issue-group' }, group.links,
        group.reason ? el('span', { class: 'issue-reason', text: label('reasons', group.reason) }) : null);
    });
  }
  function cellTitle(result) {
    var lines = [];
    if (result.reason) lines.push(t('tip.reason', { text: label('reasons', result.reason) }));
    if (result.detail) lines.push(t('tip.detail', { text: result.detail }));
    lines.push(t('tip.last.run', { time: fullTime(result.last_run_at), ago: ago(result.last_run_at) }));
    lines.push(result.last_pass_at
      ? t('tip.last.pass', { time: fullTime(result.last_pass_at), ago: ago(result.last_pass_at) })
      : t('tip.never.passed'));
    return lines.join('\n');
  }

  // The two ways the board is grouped. Under a model the rows are channels;
  // under a supplier they are models. Each says how to name a group, how to
  // name a row under it, and which text to use.
  var GROUPS = {
    model: {
      list: function (board) { return board.models; },
      key: function (group) { return 'm:' + group.model; },
      title: function (group) { return el('h2', { class: 'model-name', text: group.model }); },
      total: function (group) { return t('counts.channels', { n: group.channels }); },
      size: function (group) { return group.channels; },
      rowName: function (row) {
        return [el('span', { class: 'issue-channel', text: row.channel_name }), el('span', { class: 'issue-id', text: row.channel_id })];
      },
      rowCell: function (row) {
        return [el('div', { class: 'ch-name', text: row.channel_name }), el('div', { class: 'ch-id', text: row.channel_id }),
          row.upstream_model && row.upstream_model !== row.model
            ? el('div', { class: 'ch-upstream', title: t('upstream.model'), text: '→ ' + row.upstream_model }) : null];
      },
      column: 'col.channel', all: 'all.channels', allPass: 'all.pass', allPassPartial: 'all.pass.partial'
    },
    supplier: {
      list: function (board) { return board.suppliers || []; },
      key: function (group) { return 's:' + group.channel_id; },
      title: function (group) {
        return [el('h2', { class: 'model-name supplier-name', text: group.channel_name }), el('span', { class: 'issue-id', text: group.channel_id })];
      },
      total: function (group) { return t('counts.models', { n: group.models }); },
      size: function (group) { return group.models; },
      rowName: function (row) { return el('span', { class: 'issue-channel mono', text: row.model }); },
      rowCell: function (row) {
        return [el('div', { class: 'ch-name mono', text: row.model }),
          row.upstream_model && row.upstream_model !== row.model
            ? el('div', { class: 'ch-upstream', title: t('upstream.model'), text: '→ ' + row.upstream_model }) : null];
      },
      column: 'col.model', all: 'all.models', allPass: 'all.pass.models', allPassPartial: 'all.pass.models.partial'
    }
  };

  // The rows of a group that did not pass, failed first.
  function renderIssues(board, kindOfGroup, group) {
    var items = [];
    group.rows.forEach(function (row) {
      if (row.status !== 'fail' && row.status !== 'inconclusive') return;
      var kinds = board.kinds.filter(function (kind) {
        var result = row.kinds[kind];
        return result && (result.status === 'fail' || result.status === 'inconclusive');
      });
      items.push(el('li', { class: 'issue is-' + row.status },
        badge(row.status),
        kindOfGroup.rowName(row),
        el('span', { class: 'issue-kinds' }, kindProblems(row, kinds))));
    });
    if (items.length) return el('ul', { class: 'issues' }, items);
    if (group.status === 'pending') return el('p', { class: 'all-pass is-pending', text: t('no.results') });
    return el('p', { class: 'all-pass', text: group.pending
      ? t(kindOfGroup.allPassPartial, { passed: group.passed, pending: group.pending })
      : t(kindOfGroup.allPass) });
  }

  function kindCell(board, kind, result) {
    if (!result) {
      var off = board.off_kinds.indexOf(kind) >= 0;
      return el('span', { class: 'badge s-' + (off ? 'off' : 'na'), title: t(off ? 'cell.off.title' : 'cell.na.title'), text: t(off ? 'cell.off' : 'cell.na') });
    }
    return el('button', {
      type: 'button', class: 'cell', title: cellTitle(result),
      'aria-label': label('kinds', kind) + ': ' + label('status', result.status),
      onclick: function () { window.CP_openRun(result.last_run_id); }
    }, badge(result.status));
  }

  // What answered a row in the window. One origin reads as plain text; more
  // than one is marked, and the tooltip counts the runs of each.
  function originCell(row) {
    var shares = row.origins || [];
    if (!row.origin) return el('span', { class: 'muted', title: t('origin.none'), text: '—' });
    var lines = shares.map(function (share) {
      return t('origin.runs', { name: label('origins', share.origin), n: share.runs, ago: ago(share.last_run_at) });
    });
    if (row.origin === 'mixed') {
      return el('span', { class: 'badge s-inconclusive', title: [t('origin.mixed.title')].concat(lines).join('\n'), text: label('origins', 'mixed') });
    }
    return el('span', { class: 'origin' + (row.origin === 'other' ? ' is-other' : ''), title: lines.join('\n'), text: label('origins', row.origin) });
  }

  function renderRows(board, kindOfGroup, group) {
    var head = el('tr', null,
      el('th', { text: t(kindOfGroup.column) }),
      el('th', { title: t('origin.title'), text: t('col.origin') }),
      el('th', { text: t('metric.avail') }),
      el('th', { text: t('metric.ttft') }),
      board.kinds.map(function (kind) { return el('th', { text: label('kinds', kind) }); }));
    var body = group.rows.map(function (row) {
      return el('tr', null,
        el('td', null, kindOfGroup.rowCell(row)),
        el('td', null, originCell(row)),
        el('td', { class: 'num', title: t('avail.title', { passed: row.runs_passed, runs: row.runs }), text: percent(row.runs_passed, row.runs) }),
        el('td', { class: 'num', text: ms(row.first_text_p50_ms) + ' / ' + ms(row.first_text_p95_ms) }),
        board.kinds.map(function (kind) { return el('td', null, kindCell(board, kind, row.kinds[kind])); }));
    });
    // Which sections were opened or closed by hand is kept per group, so a
    // model and a supplier of the same name do not share it.
    var key = kindOfGroup.key(group);
    var open = state.open[key];
    if (open == null) open = group.status === 'fail';
    var details = el('details', { class: 'rows', open: open },
      el('summary', { text: t(kindOfGroup.all, { n: kindOfGroup.size(group) }) }),
      el('div', { class: 'table-scroll' }, el('table', null, el('thead', null, head), el('tbody', null, body))));
    details.addEventListener('toggle', function () { state.open[key] = details.open; });
    return details;
  }

  // One card for a group: a model with its channels, or a supplier with its
  // models.
  function renderGroup(board, kindOfGroup, group) {
    var counts = el('span', { class: 'model-counts' },
      kindOfGroup.total(group), ' · ',
      el('b', { text: t('counts.passed', { n: group.passed }) }),
      group.failed ? [' · ', el('b', { class: 'c-fail', text: t('counts.failed', { n: group.failed }) })] : null,
      group.inconclusive ? [' · ', el('b', { class: 'c-warn', text: t('counts.inconclusive', { n: group.inconclusive }) })] : null,
      group.pending ? [' · ', t('counts.pending', { n: group.pending })] : null);
    return el('section', { class: 'model is-' + group.status },
      el('div', { class: 'model-head' },
        el('div', { class: 'model-title' }, kindOfGroup.title(group), badge(group.status), counts),
        el('div', { class: 'metrics' },
          el('span', { title: t('avail.title', { passed: group.runs_passed, runs: group.runs }) }, t('metric.avail') + ' ', el('b', { text: percent(group.runs_passed, group.runs) })),
          el('span', null, t('metric.ttft') + ' ', el('b', { text: ms(group.first_text_p50_ms) + ' / ' + ms(group.first_text_p95_ms) })),
          el('span', null, t('metric.speed') + ' ', el('b', { text: speed(group.output_speed) })))),
      renderIssues(board, kindOfGroup, group),
      renderRows(board, kindOfGroup, group));
  }

  function render() {
    applyStaticText();
    renderToolbar();
    var main = $('main');
    clear(main);
    if (MOCK) main.appendChild(el('div', { class: 'notice notice-mock', text: t('mock.banner') }));
    var board = state.board;
    if (state.error) {
      main.appendChild(el('div', { class: 'notice notice-error', role: 'alert' },
        el('span', { text: board
          ? t('err.refresh', { message: state.error, time: clock(new Date(state.loadedAt)) })
          : t('err.load', { message: state.error }) }),
        el('button', { type: 'button', class: 'btn btn-small', onclick: load, text: t('retry') })));
    }
    if (!board) {
      if (!state.error) main.appendChild(el('p', { class: 'empty', text: t('loading') }));
      return;
    }
    if (!board.models.length) {
      main.appendChild(el('div', { class: 'empty' },
        el('p', { text: t('empty.models') }),
        el('button', { type: 'button', class: 'btn btn-primary', onclick: function () { showView('channels'); }, text: t('ch.add') })));
      return;
    }
    var kindOfGroup = GROUPS[state.group];
    main.appendChild(renderTiles(board, kindOfGroup));
    if (board.models.every(function (model) { return model.status === 'pending'; })) {
      main.appendChild(el('div', { class: 'notice', text: t('empty.results') }));
    }
    kindOfGroup.list(board).forEach(function (group) { main.appendChild(renderGroup(board, kindOfGroup, group)); });
  }

  // ---- events -------------------------------------------------------------
  function closeDialog(dialog) { if (dialog.open) dialog.close(); }
  document.querySelectorAll('dialog').forEach(function (dialog) {
    dialog.addEventListener('click', function (event) {
      if (event.target === dialog || event.target.closest('[data-close]')) closeDialog(dialog);
    });
  });
  document.querySelectorAll('[data-lang]').forEach(function (node) {
    node.addEventListener('click', function () {
      state.lang = node.getAttribute('data-lang');
      store.set('cp.lang', state.lang);
      render();
      if (window.CP_rerenderRun) window.CP_rerenderRun();
      if (state.view === 'channels') window.CP_showChannels(false);
      if (state.view === 'settings') window.CP_showSettings(false);
      if (state.view === 'tokens') window.CP_showTokens(false);
      applyRole();
    });
  });
  document.querySelectorAll('[data-hours]').forEach(function (node) {
    node.addEventListener('click', function () {
      state.hours = Number(node.getAttribute('data-hours'));
      store.set('cp.hours', String(state.hours));
      applyStaticText();
      load();
    });
  });
  document.querySelectorAll('[data-view]').forEach(function (node) {
    node.addEventListener('click', function () { showView(node.getAttribute('data-view')); });
  });
  // Switching the grouping redraws what is already loaded: both groupings
  // come in the same answer.
  document.querySelectorAll('[data-group]').forEach(function (node) {
    node.addEventListener('click', function () {
      state.group = node.getAttribute('data-group') === 'supplier' ? 'supplier' : 'model';
      store.set('cp.group', state.group);
      render();
    });
  });
  $('refresh-btn').addEventListener('click', load);
  $('logout-btn').addEventListener('click', function () { showLogin(''); });
  $('probe-btn').addEventListener('click', function () { $('confirm-dialog').showModal(); });
  $('confirm-ok').addEventListener('click', function () {
    closeDialog($('confirm-dialog'));
    api('POST', '/api/probe', {}).then(function (data) {
      toast(t('probe.queued', { n: data.queued }));
      setTimeout(load, 4000);
    }, function (error) {
      if (error.status === 401) return;
      toast(error.status === 409 ? t('probe.busy') : t('probe.failed', { message: error.message }), true);
    });
  });
  $('login-form').addEventListener('submit', function (event) {
    event.preventDefault();
    var token = $('token-input').value.trim();
    if (!token) { showLogin(t('login.empty')); return; }
    state.token = token;
    store.set('cp.token', token);
    showApp();
  });
  document.addEventListener('visibilitychange', function () {
    if (document.hidden) { stopTimer(); return; }
    if (state.view !== 'board') return;
    if (!$('app').hidden && Date.now() - state.loadedAt > REFRESH_MS) load(); else schedule();
  });

  // What the scripts loaded after this one need from the board.
  window.CP = { t: t, label: label, el: el, clear: clear, api: api, badge: badge, toast: toast, fullTime: fullTime, ago: ago, ms: ms, $: $ };

  // The page starts once every script is loaded. This script comes before
  // run.js and channels.js, and a reload on the channels page would call
  // into them before they exist.
  function start() {
    applyStaticText();
    if (MOCK || state.token) showApp(); else showLogin('');
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start);
  else start();
})();
