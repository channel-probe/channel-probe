// The run detail dialog: what one probe run checked, and every request it
// sent with the body and the stream that came back.
(function () {
  'use strict';

  var CP = window.CP;
  var t = CP.t, label = CP.label, el = CP.el;
  var current = null;

  function copyButton(text) {
    var button = el('button', { type: 'button', class: 'btn btn-small', text: t('copy') });
    button.addEventListener('click', function () {
      var done = function (ok) {
        button.textContent = t(ok ? 'copied' : 'copy.failed');
        setTimeout(function () { button.textContent = t('copy'); }, 1500);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(fallbackCopy(text)); });
      } else {
        done(fallbackCopy(text));
      }
    });
    return button;
  }
  // The clipboard API needs a secure context; a board on plain http does not
  // have one.
  function fallbackCopy(text) {
    var area = el('textarea', { 'aria-hidden': 'true', style: 'position:fixed;left:-9999px;top:0' });
    area.value = text;
    document.body.appendChild(area);
    area.select();
    var ok = false;
    try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
    area.remove();
    return ok;
  }

  function copyable(text) {
    if (!text) return el('span', { class: 'muted', text: '—' });
    return el('span', { class: 'copyable' }, el('span', { class: 'mono', text: text }), copyButton(text));
  }

  function pretty(text) {
    try { return JSON.stringify(JSON.parse(text), null, 2); } catch (e) { return text; }
  }

  function bodyBlock(title, text, isJson) {
    if (!text) {
      return el('div', { class: 'body muted' }, title + ' ' + t('body.empty'));
    }
    var shown = isJson ? pretty(text) : text;
    return el('details', { class: 'body' },
      el('summary', { text: title + ' · ' + t('body.chars', { n: text.length }) }),
      el('div', { class: 'body-tools' }, copyButton(shown)),
      el('pre', { tabindex: '0', text: shown }));
  }

  function pair(list, name, value) {
    list.appendChild(el('dt', { text: name }));
    var dd = el('dd');
    if (value != null && typeof value === 'object') dd.appendChild(value); else dd.textContent = value == null || value === '' ? '—' : String(value);
    list.appendChild(dd);
  }

  function renderRequest(request) {
    var facts = el('dl', { class: 'kv' });
    pair(facts, t('req.id'), copyable(request.request_id));
    pair(facts, t('req.upstream.id'), copyable(request.upstream_request_id));
    pair(facts, t('req.first.token') + ' / ' + t('req.first.text'), CP.ms(request.first_token_ms) + ' / ' + CP.ms(request.first_text_ms));
    pair(facts, t('req.total') + ' / ' + t('req.max.gap'), CP.ms(request.total_ms) + ' / ' + CP.ms(request.max_gap_ms));
    pair(facts, t('req.input') + ' / ' + t('req.output'), request.input_tokens + ' / ' + request.output_tokens);
    pair(facts, t('req.cache.read') + ' / ' + t('req.cache.write'), request.cache_read_tokens + ' / ' + request.cache_write_tokens);
    var ok = request.status_code === 200;
    return el('div', { class: 'request' },
      el('div', { class: 'request-head' },
        el('span', { text: t('req.step', { n: request.step }) }),
        el('span', { class: 'badge s-' + (ok ? 'pass' : 'fail'), text: t('req.status') + ' ' + (request.status_code || '—') })),
      facts,
      request.error_message ? el('div', { class: 'request-error' }, t('req.error') + '：', el('span', { class: 'mono', text: request.error_message })) : null,
      bodyBlock(t('req.body'), request.request_body, true),
      bodyBlock(t('req.response'), request.response_body, false));
  }

  function renderRun(run) {
    var body = CP.$('run-body');
    CP.clear(body);

    var facts = el('dl', { class: 'kv' });
    pair(facts, t('run.channel'), el('span', null, run.channel_name + ' ', el('span', { class: 'mono muted', text: run.channel_id })));
    pair(facts, t('run.model'), el('span', { class: 'mono', text: run.model }));
    if (run.upstream_model && run.upstream_model !== run.model) {
      pair(facts, t('run.upstream'), el('span', { class: 'mono', text: run.upstream_model }));
    }
    pair(facts, t('run.kind'), label('kinds', run.kind));
    if (run.origin) pair(facts, t('run.origin'), el('span', { title: t('origin.title') }, label('origins', run.origin) + ' ', el('span', { class: 'mono muted', text: run.origin })));
    pair(facts, t('run.status'), CP.badge(run.status));
    if (run.reason) pair(facts, t('run.reason'), el('span', null, label('reasons', run.reason) + ' ', el('span', { class: 'mono muted', text: run.reason })));
    if (run.detail) pair(facts, t('run.detail'), run.detail);
    pair(facts, t('run.at'), CP.fullTime(run.run_at) + '（' + CP.ago(run.run_at) + '）');
    pair(facts, t('run.id'), copyable(run.run_id));
    body.appendChild(facts);

    var what = label('kindDesc', run.kind);
    if (what && what !== run.kind) {
      body.appendChild(el('div', null,
        el('div', { class: 'section-title', text: t('run.what') }),
        el('div', { class: 'what', text: what })));
    }

    var checks = run.checks || [];
    var checksSection = el('div', null, el('div', { class: 'section-title', text: t('run.checks') }));
    if (!checks.length) {
      checksSection.appendChild(el('p', { class: 'muted', text: t('run.checks.empty') }));
    } else {
      checksSection.appendChild(el('div', { class: 'table-scroll' }, el('table', { class: 'checks' },
        el('thead', null, el('tr', null,
          el('th', { text: t('chk.name') }), el('th', { text: t('chk.step') }), el('th', { text: t('chk.result') }),
          el('th', { text: t('chk.expected') }), el('th', { text: t('chk.actual') }))),
        el('tbody', null, checks.map(function (check) {
          return el('tr', null,
            el('td', null, label('checks', check.name)),
            el('td', { class: 'num', text: check.step ? String(check.step) : '—' }),
            el('td', null, CP.badge(check.status)),
            el('td', { class: 'mono', text: check.expected }),
            el('td', { class: 'mono', text: check.actual }));
        })))));
    }
    body.appendChild(checksSection);

    var requests = run.requests || [];
    var requestsSection = el('div', null, el('div', { class: 'section-title', text: t('run.requests', { n: requests.length }) }));
    if (!requests.length) requestsSection.appendChild(el('p', { class: 'muted', text: t('run.requests.empty') }));
    requests.forEach(function (request) { requestsSection.appendChild(renderRequest(request)); });
    body.appendChild(requestsSection);
  }

  // CP_openRun opens the detail of one run by its id.
  window.CP_openRun = function (runId) {
    if (!runId) return;
    var dialog = CP.$('run-dialog');
    var body = CP.$('run-body');
    current = null;
    CP.clear(body);
    body.appendChild(el('p', { class: 'muted', text: t('loading') }));
    if (!dialog.open) dialog.showModal();
    CP.api('GET', '/api/runs/' + encodeURIComponent(runId)).then(function (run) {
      current = run;
      renderRun(run);
    }, function (error) {
      if (error.status === 401) { if (dialog.open) dialog.close(); return; }
      CP.clear(body);
      body.appendChild(el('div', { class: 'notice notice-error', role: 'alert', text: t('err.load', { message: error.message }) }));
    });
  };

  // CP_rerenderRun redraws the open dialog after a language switch.
  window.CP_rerenderRun = function () {
    if (current && CP.$('run-dialog').open) renderRun(current);
  };
})();
