// The dialog to add or edit a channel, with a connection test that runs
// before anything is saved.
(function () {
  'use strict';

  var CP = window.CP;
  var t = CP.t, el = CP.el;

  function field(labelText, hint, control) {
    return el('div', { class: 'field' },
      el('label', { class: 'field-label', for: control.id, text: labelText }),
      control,
      hint ? el('p', { class: 'field-hint', text: hint }) : null);
  }
  function input(id, value, attrs) {
    var node = el('input', Object.assign({ id: id, class: 'input', type: 'text', autocomplete: 'off', spellcheck: 'false' }, attrs || {}));
    node.value = value || '';
    return node;
  }
  function checkbox(id, checked, labelText, hint) {
    var box = el('input', { id: id, type: 'checkbox' });
    box.checked = !!checked;
    return {
      box: box,
      node: el('div', { class: 'field' },
        el('label', { class: 'check', for: id }, box, el('span', { text: labelText })),
        hint ? el('p', { class: 'field-hint', text: hint }) : null)
    };
  }

  // parseHeaders reads "Name: value" lines. It returns the headers, or the
  // number of the first line that is not written that way.
  function parseHeaders(text) {
    var headers = {};
    var lines = text.split('\n');
    for (var i = 0; i < lines.length; i++) {
      var line = lines[i].trim();
      if (!line) continue;
      var at = line.indexOf(':');
      if (at < 1) return { badLine: i + 1 };
      headers[line.slice(0, at).trim()] = line.slice(at + 1).trim();
    }
    return { headers: headers };
  }

  window.CP_openChannelForm = function (channel, onSaved) {
    var editing = !!channel;
    var dialog = CP.$('channel-form-dialog');
    var body = CP.$('channel-form-body');
    CP.$('channel-form-title').textContent = t(editing ? 'form.edit.title' : 'form.add.title');
    CP.clear(body);

    var id = input('cf-id', editing ? channel.id : '', { placeholder: 'relay-b', disabled: editing });
    var name = input('cf-name', editing ? channel.name : '');
    var base = input('cf-base', editing ? channel.base_url : '', { placeholder: 'https://relay.example.com', inputmode: 'url' });
    var key = input('cf-key', '', { type: 'password', autocomplete: 'new-password' });
    var auth = el('select', { id: 'cf-auth', class: 'input' },
      el('option', { value: 'bearer', text: t('form.auth.bearer') }),
      el('option', { value: 'x-api-key', text: t('form.auth.xapi') }));
    auth.value = editing ? channel.auth : 'bearer';

    var modelRows = el('div', { class: 'model-rows', id: 'cf-models' });
    function addModel(model) {
      var modelName = input('', model ? model.name : '', { placeholder: t('form.model.name'), 'aria-label': t('form.model.name') });
      var upstream = input('', model ? model.upstream : '', { placeholder: t('form.model.upstream'), 'aria-label': t('form.model.upstream') });
      var line = el('div', { class: 'model-row' }, modelName, upstream,
        el('button', { type: 'button', class: 'btn btn-small', onclick: function () { line.remove(); }, text: t('form.model.remove') }));
      modelRows.appendChild(line);
      return modelName;
    }
    (editing && channel.models.length ? channel.models : [null]).forEach(addModel);

    var cache = checkbox('cf-cache', editing ? channel.cache : true, t('form.cache'), t('form.cache.hint'));
    var signature = checkbox('cf-signature', editing && channel.signature_check, t('form.signature'), t('form.signature.hint'));
    var disabled = checkbox('cf-disabled', editing && channel.disabled, t('form.disabled'));
    var storedHeaders = editing ? channel.header_names : [];
    var headers = el('textarea', { id: 'cf-headers', class: 'input', rows: '3', spellcheck: 'false', placeholder: 'X-Tenant: acme' });
    var clearHeaders = checkbox('cf-headers-clear', false, t('form.headers.clear'));
    var version = input('cf-version', editing ? channel.anthropic_version : '', { placeholder: '2023-06-01' });

    var result = el('div', { class: 'form-result', role: 'status', 'aria-live': 'polite' });
    var testButton = el('button', { type: 'button', class: 'btn', text: t('form.test') });
    var saveButton = el('button', { type: 'submit', class: 'btn btn-primary', text: t('form.save') });

    function show(message, kind) {
      CP.clear(result);
      if (message) result.appendChild(el('div', { class: 'notice notice-' + kind, text: message }));
    }

    // collect reads the form into the body the API takes, or shows what is
    // wrong and returns null.
    function collect() {
      var models = [];
      modelRows.querySelectorAll('.model-row').forEach(function (line) {
        var inputs = line.querySelectorAll('input');
        var modelName = inputs[0].value.trim();
        if (modelName) models.push({ name: modelName, upstream: inputs[1].value.trim() });
      });
      if (!models.length) { show(t('form.err.models'), 'error'); return null; }
      var payload = {
        id: id.value.trim(), name: name.value.trim(), base_url: base.value.trim(), api_key: key.value.trim(),
        auth: auth.value, anthropic_version: version.value.trim(), models: models,
        cache: cache.box.checked, signature_check: signature.box.checked, disabled: disabled.box.checked
      };
      var parsed = parseHeaders(headers.value);
      if (parsed.badLine) { show(t('form.err.headers', { n: parsed.badLine }), 'error'); return null; }
      // Headers are sent only when they change, so the stored ones are kept.
      if (Object.keys(parsed.headers).length) payload.headers = parsed.headers;
      else if (!editing || clearHeaders.box.checked) payload.headers = {};
      return payload;
    }

    function busy(on, button, textKey, idleKey) {
      testButton.disabled = on;
      saveButton.disabled = on;
      button.textContent = t(on ? textKey : idleKey);
    }

    testButton.addEventListener('click', function () {
      var payload = collect();
      if (!payload) return;
      busy(true, testButton, 'form.testing', 'form.test');
      show('', '');
      CP.api('POST', '/api/channels/test', payload).then(function (data) {
        if (data.ok) {
          show(t('form.test.ok', { model: data.model, first: CP.ms(data.first_text_ms), total: CP.ms(data.total_ms) }), 'ok');
        } else {
          show(t('form.test.fail', { reason: CP.label('reasons', data.reason), detail: data.error_message || data.detail || '' }), 'error');
        }
      }, function (error) {
        if (error.status !== 401) show(error.message, 'error');
      }).then(function () { busy(false, testButton, 'form.testing', 'form.test'); });
    });

    var form = el('form', { class: 'channel-form', novalidate: true },
      field(t('form.id'), editing ? '' : t('form.id.hint'), id),
      field(t('form.name'), t('form.name.hint'), name),
      field(t('form.base'), t('form.base.hint'), base),
      field(t('form.key'), editing ? t('form.key.hint.edit', { hint: channel.key_unreadable ? t('ch.key.unreadable') : (channel.key_hint || '••••') }) : t('form.key.hint.new'), key),
      field(t('form.auth'), '', auth),
      el('div', { class: 'field' },
        el('div', { class: 'field-label', text: t('form.models') }),
        modelRows,
        el('button', { type: 'button', class: 'btn btn-small', onclick: function () { addModel(null).focus(); }, text: t('form.model.add') }),
        el('p', { class: 'field-hint', text: t('form.models.hint') })),
      el('details', { class: 'advanced' },
        el('summary', { text: t('form.advanced') }),
        cache.node, signature.node,
        field(t('form.headers'), storedHeaders.length ? t('form.headers.keep', { names: storedHeaders.join(', ') }) : t('form.headers.hint'), headers),
        storedHeaders.length ? clearHeaders.node : null,
        field(t('form.version'), '', version),
        disabled.node),
      result,
      el('p', { class: 'field-hint', text: t('form.test.note') }),
      el('div', { class: 'form-actions' },
        el('button', { type: 'button', class: 'btn', 'data-close': true, text: t('cancel') }),
        testButton, saveButton));

    form.addEventListener('submit', function (event) {
      event.preventDefault();
      var payload = collect();
      if (!payload) return;
      busy(true, saveButton, 'form.saving', 'form.save');
      var request = editing
        ? CP.api('PUT', '/api/channels/' + encodeURIComponent(channel.id), payload)
        : CP.api('POST', '/api/channels', payload);
      request.then(function () {
        dialog.close();
        CP.toast(t(editing ? 'ch.saved' : 'ch.created'));
        if (onSaved) onSaved();
      }, function (error) {
        if (error.status !== 401) show(error.message, 'error');
        busy(false, saveButton, 'form.saving', 'form.save');
      });
    });

    body.appendChild(form);
    dialog.showModal();
    (editing ? name : id).focus();
  };
})();
