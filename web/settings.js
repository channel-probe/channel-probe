// The settings page: how often probes run, alerts and retention. A save is
// in force at once. The form is built from what GET /api/settings returns,
// including the range and the default of every number.
(function () {
  'use strict';

  var CP = window.CP;
  var t = CP.t, el = CP.el;
  var state = { settings: null, error: '', saving: false };
  // The inputs of the form now on screen, by setting name.
  var inputs = {};

  // The numeric settings: name in the API, where it sits in the payload,
  // label key, unit key and whether it is an interval in seconds.
  var INTERVALS = [
    { name: 'liveness_interval_seconds', group: 'probe', label: 'st.liveness', interval: true },
    { name: 'stream_interval_seconds', group: 'probe', label: 'st.stream', interval: true },
    { name: 'authenticity_interval_seconds', group: 'probe', label: 'st.authenticity', interval: true },
    { name: 'recall_interval_seconds', group: 'probe', label: 'st.recall', interval: true },
    { name: 'cache_interval_seconds', group: 'probe', label: 'st.cache', interval: true },
    { name: 'effort_interval_seconds', group: 'probe', label: 'st.effort', interval: true },
    { name: 'retry_interval_seconds', group: 'probe', label: 'st.retry', interval: true }
  ];
  var LIMITS = [
    { name: 'concurrency', group: 'probe', label: 'st.concurrency', unit: 'st.unit.count' },
    { name: 'slow_first_token_ms', group: 'probe', label: 'st.slow', unit: 'st.unit.ms' },
    { name: 'stall_gap_ms', group: 'probe', label: 'st.stall', unit: 'st.unit.ms' },
    { name: 'request_timeout_seconds', group: 'probe', label: 'st.timeout', unit: 'st.unit.seconds' }
  ];
  var ALERT = [
    { name: 'alert_threshold', group: 'alert', label: 'st.threshold', unit: 'st.unit.times' },
    { name: 'alert_cooldown_minutes', group: 'alert', label: 'st.cooldown', unit: 'st.unit.minutes' }
  ];
  var RETENTION = [{ name: 'retention_days', group: '', label: 'st.retention', unit: 'st.unit.days' }];
  var ALL = INTERVALS.concat(LIMITS, ALERT, RETENTION);

  function valueOf(settings, field) { return field.group ? settings[field.group][field.name] : settings[field.name]; }

  // duration reads seconds as the largest unit that divides them evenly.
  function duration(seconds) {
    if (seconds % 86400 === 0) return t('st.dur.d', { n: seconds / 86400 });
    if (seconds % 3600 === 0) return t('st.dur.h', { n: seconds / 3600 });
    if (seconds % 60 === 0) return t('st.dur.m', { n: seconds / 60 });
    return t('st.dur.s', { n: seconds });
  }

  function readNumber(field) {
    var raw = inputs[field.name].value.trim();
    return /^-?\d+$/.test(raw) ? Number(raw) : NaN;
  }

  // What the number in a field means, shown beside it as it is typed.
  function meaning(field) {
    var value = readNumber(field);
    if (!field.interval || isNaN(value)) return '';
    if (value === 0 && state.settings.limits[field.name].zero_off) return t('st.off');
    if (value <= 0) return '';
    return field.name === 'retry_interval_seconds' ? duration(value) : t('st.every', { text: duration(value) });
  }

  // The requests a day the intervals on screen add up to: per channel and
  // model for every kind but liveness, which runs once per channel. A run
  // sends 1 request for stream and authenticity, 5 for recall and 2 for
  // cache; the effort probe is left out, as it runs on a few models only.
  // A channel with the signature check on sends 2 more per authenticity run,
  // which this leaves out too.
  function estimate() {
    var perDay = function (name) {
      var value = Number(inputs[name].value);
      return value > 0 ? 86400 / value : 0;
    };
    var perPair = perDay('stream_interval_seconds') + perDay('authenticity_interval_seconds')
      + perDay('recall_interval_seconds') * 5 + perDay('cache_interval_seconds') * 2;
    return t('st.estimate', { perPair: Math.round(perPair), perChannel: Math.round(perDay('liveness_interval_seconds')) });
  }

  function numberField(field) {
    var limit = state.settings.limits[field.name];
    var input = el('input', { id: 'st-' + field.name, class: 'input input-num', type: 'text', inputmode: 'numeric', autocomplete: 'off' });
    input.value = String(valueOf(state.settings, field));
    inputs[field.name] = input;
    var meaningNode = el('span', { class: 'st-meaning' });
    var refresh = function () {
      meaningNode.textContent = meaning(field);
      var est = document.getElementById('st-estimate');
      if (est) est.textContent = estimate();
      markDirty();
    };
    input.addEventListener('input', refresh);
    var defaultValue = valueOf(state.settings.defaults, field);
    var range = t(limit.zero_off ? 'st.range.off' : 'st.range', { min: limit.min, max: limit.max });
    var node = el('div', { class: 'st-row' },
      el('label', { class: 'st-label', for: input.id },
        el('span', { class: 'field-label', text: t(field.label) }),
        el('span', { class: 'field-hint', text: t(field.label + '.hint') })),
      el('div', { class: 'st-control' },
        el('div', { class: 'st-input' }, input,
          el('span', { class: 'st-unit', text: t(field.interval ? 'st.unit.seconds' : field.unit) }), meaningNode),
        el('div', { class: 'field-hint', text: range + ' · ' + t('st.default', { value: defaultValue }) })));
    setTimeout(function () { meaningNode.textContent = meaning(field); }, 0);
    return node;
  }

  function section(titleKey, hintKey, children) {
    return el('section', { class: 'card st-section' },
      el('h3', { class: 'st-title', text: t(titleKey) }),
      hintKey ? el('p', { class: 'page-intro', text: t(hintKey) }) : null,
      children);
  }

  function secretField(id, labelKey, isSet, hintNew, hintSet, clearKey) {
    var input = el('input', { id: id, class: 'input', type: 'password', autocomplete: 'new-password', spellcheck: 'false' });
    inputs[id] = input;
    input.addEventListener('input', markDirty);
    // The box to remove a stored value exists only when one is stored.
    var clearRow = null;
    if (isSet) {
      var clear = el('input', { id: id + '-clear', type: 'checkbox' });
      inputs[id + '-clear'] = clear;
      clear.addEventListener('change', markDirty);
      clearRow = el('label', { class: 'check st-clear', for: clear.id }, clear, el('span', { text: t(clearKey) }));
    }
    return el('div', { class: 'st-row' },
      el('label', { class: 'st-label', for: id },
        el('span', { class: 'field-label', text: t(labelKey) }),
        el('span', { class: 'field-hint', text: isSet ? hintSet : hintNew })),
      el('div', { class: 'st-control' }, input, clearRow));
  }

  // wantsClear says the box to remove a stored value is on the page and ticked.
  function wantsClear(id) {
    var box = inputs[id + '-clear'];
    return !!box && box.checked;
  }

  function markDirty() {
    var bar = document.getElementById('st-dirty');
    if (bar) bar.hidden = false;
  }

  // collect reads the form into the body the API takes, or shows what is
  // wrong and returns null.
  function collect(show) {
    var payload = { probe: {}, alert: {} };
    for (var i = 0; i < ALL.length; i++) {
      var field = ALL[i];
      var limit = state.settings.limits[field.name];
      var value = readNumber(field);
      var name = t(field.label);
      if (isNaN(value)) { show(t('st.err.number', { name: name })); inputs[field.name].focus(); return null; }
      if (!(limit.zero_off && value === 0) && (value < limit.min || value > limit.max)) {
        show(t(limit.zero_off ? 'st.err.range.off' : 'st.err.range', { name: name, min: limit.min, max: limit.max }));
        inputs[field.name].focus();
        return null;
      }
      if (field.group) payload[field.group][field.name] = value; else payload[field.name] = value;
    }
    payload.alert.language = inputs.language.value;
    var webhook = inputs['st-webhook'].value.trim();
    var secret = inputs['st-secret'].value.trim();
    if (webhook) payload.alert.dingtalk_webhook_url = webhook;
    else if (wantsClear('st-webhook')) payload.alert.clear_dingtalk_webhook = true;
    if (secret) payload.alert.dingtalk_secret = secret;
    else if (wantsClear('st-secret')) payload.alert.clear_dingtalk_secret = true;
    return payload;
  }

  function load() {
    return CP.api('GET', '/api/settings').then(function (data) {
      state.settings = data;
      state.error = '';
    }, function (error) {
      if (error.status === 401) return;
      state.error = error.message;
    }).then(render);
  }

  function render() {
    var main = CP.$('settings');
    if (main.hidden) return;
    CP.clear(main);
    inputs = {};
    main.appendChild(el('div', { class: 'page-head' }, el('div', null,
      el('h2', { class: 'page-title', text: t('st.title') }),
      el('p', { class: 'page-intro', text: t('st.intro') }))));
    if (state.error) {
      main.appendChild(el('div', { class: 'notice notice-error', role: 'alert' },
        el('span', { text: t('err.load', { message: state.error }) }),
        el('button', { type: 'button', class: 'btn btn-small', onclick: load, text: t('retry') })));
    }
    var s = state.settings;
    if (!s) {
      if (!state.error) main.appendChild(el('p', { class: 'empty', text: t('loading') }));
      return;
    }

    var result = el('div', { class: 'form-result', role: 'status', 'aria-live': 'polite' });
    var show = function (message, kind) {
      CP.clear(result);
      if (message) result.appendChild(el('div', { class: 'notice notice-' + (kind || 'error'), text: message }));
    };

    var language = el('select', { id: 'st-language', class: 'input' },
      el('option', { value: 'zh', text: '中文' }), el('option', { value: 'en', text: 'English' }));
    language.value = s.alert.language;
    language.addEventListener('change', markDirty);
    inputs.language = language;

    var testButton = el('button', { type: 'button', class: 'btn', text: t('st.test.alert') });
    var saveButton = el('button', { type: 'submit', class: 'btn btn-primary', text: t('st.save') });
    var busy = function (on, button, busyKey, idleKey) {
      testButton.disabled = on;
      saveButton.disabled = on;
      button.textContent = t(on ? busyKey : idleKey);
    };

    testButton.addEventListener('click', function () {
      var payload = collect(show);
      if (!payload) return;
      // With no address typed and none stored there is nowhere to send it;
      // say so here instead of asking the service.
      if (!payload.alert.dingtalk_webhook_url && (!s.alert.dingtalk_webhook_set || payload.alert.clear_dingtalk_webhook)) {
        show(t('st.test.norobot'));
        inputs['st-webhook'].focus();
        return;
      }
      busy(true, testButton, 'st.test.sending', 'st.test.alert');
      show('');
      CP.api('POST', '/api/settings/test-alert', payload).then(function (data) {
        show(data.ok ? t('st.test.ok') : t('st.test.fail', { message: data.message }), data.ok ? 'ok' : 'error');
      }, function (error) {
        if (error.status !== 401) show(t('st.test.fail', { message: error.message }));
      }).then(function () { busy(false, testButton, 'st.test.sending', 'st.test.alert'); });
    });

    var form = el('form', { class: 'st-form', novalidate: true },
      s.secrets_unreadable ? el('div', { class: 'notice notice-error', role: 'alert', text: t('st.secrets.unreadable') }) : null,
      section('st.sec.intervals', 'st.sec.intervals.hint', [
        INTERVALS.map(numberField),
        el('p', { class: 'st-estimate', id: 'st-estimate' })
      ]),
      section('st.sec.limits', '', LIMITS.map(numberField)),
      section('st.sec.alert', 'st.sec.alert.hint', [
        secretField('st-webhook', 'st.webhook', s.alert.dingtalk_webhook_set, t('st.webhook.hint.new'),
          t('st.webhook.hint.set', { hint: s.alert.dingtalk_webhook_hint || '••••' }), 'st.webhook.clear'),
        secretField('st-secret', 'st.secret', s.alert.dingtalk_secret_set, t('st.secret.hint.new'), t('st.secret.hint.set'), 'st.secret.clear'),
        ALERT.map(numberField),
        el('div', { class: 'st-row' },
          el('label', { class: 'st-label', for: language.id }, el('span', { class: 'field-label', text: t('st.language') })),
          el('div', { class: 'st-control' }, language)),
        el('div', { class: 'st-row' }, el('div', { class: 'st-label' }), el('div', { class: 'st-control' }, testButton))
      ]),
      section('st.sec.retention', '', RETENTION.map(numberField)),
      result,
      el('div', { class: 'st-actions' },
        el('span', { class: 'st-dirty', id: 'st-dirty', hidden: true, text: t('st.dirty') }),
        el('span', { class: 'muted st-updated', text: s.updated_at ? t('st.updated', { time: CP.fullTime(s.updated_at) }) : t('st.never') }),
        el('button', { type: 'button', class: 'btn', onclick: function () {
          ALL.forEach(function (field) { inputs[field.name].value = String(valueOf(s.defaults, field)); inputs[field.name].dispatchEvent(new Event('input')); });
          show(t('st.reset.done'), 'ok');
        }, text: t('st.reset') }),
        el('button', { type: 'button', class: 'btn', onclick: render, text: t('st.discard') }),
        saveButton));

    form.addEventListener('submit', function (event) {
      event.preventDefault();
      var payload = collect(show);
      if (!payload) return;
      busy(true, saveButton, 'st.saving', 'st.save');
      CP.api('PUT', '/api/settings', payload).then(function (data) {
        state.settings = data;
        CP.toast(t('st.saved'));
        render();
      }, function (error) {
        if (error.status !== 401) show(t('st.failed', { message: error.message }));
        busy(false, saveButton, 'st.saving', 'st.save');
      });
    });
    main.appendChild(form);
    document.getElementById('st-estimate').textContent = estimate();

    var fixed = el('dl', { class: 'kv' });
    var pair = function (name, value) { fixed.appendChild(el('dt', { text: name })); fixed.appendChild(el('dd', { class: 'mono', text: value })); };
    pair(t('st.fixed.listen'), s.fixed.listen);
    pair(t('st.fixed.db'), s.fixed.database_path);
    pair(t('st.fixed.secret'), t(s.fixed.encryption_secret_set ? 'st.fixed.secret.set' : 'st.fixed.secret.file'));
    pair(t('st.fixed.token'), t('st.fixed.token.note'));
    main.appendChild(section('st.sec.fixed', 'st.sec.fixed.hint', fixed));
  }

  // CP_showSettings is called when the settings tab is opened or the
  // language changes.
  window.CP_showSettings = function (reload) {
    render();
    if (reload || !state.settings) load();
  };
})();
