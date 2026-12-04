// The access token page: the tokens that were issued, issuing a new one and
// revoking one. A token is shown in full once, right after it is issued.
(function () {
  'use strict';

  var CP = window.CP;
  var t = CP.t, el = CP.el;
  var state = { tokens: null, error: '' };

  function load() {
    return CP.api('GET', '/api/tokens').then(function (data) {
      state.tokens = data.items || [];
      state.error = '';
    }, function (error) {
      if (error.status === 401) return;
      state.error = error.message;
    }).then(render);
  }

  function failed(error) {
    if (error.status === 401) return;
    CP.toast(t('ch.failed', { message: error.message }), true);
  }

  function copyButton(text) {
    var button = el('button', { type: 'button', class: 'btn btn-small', text: t('copy') });
    button.addEventListener('click', function () {
      var done = function (ok) {
        button.textContent = t(ok ? 'copied' : 'copy.failed');
        setTimeout(function () { button.textContent = t('copy'); }, 1500);
      };
      var fallback = function () {
        // The clipboard API needs a secure context; a board on plain http
        // does not have one.
        var area = el('textarea', { 'aria-hidden': 'true', style: 'position:fixed;left:-9999px;top:0' });
        area.value = text;
        document.body.appendChild(area);
        area.select();
        var ok = false;
        try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
        area.remove();
        return ok;
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(fallback()); });
      } else {
        done(fallback());
      }
    });
    return button;
  }

  // The token itself, shown once after it was issued.
  function showIssued(token, item) {
    var dialog = CP.$('token-issued-dialog');
    var body = CP.$('token-issued-body');
    CP.clear(body);
    var value = el('code', { class: 'token-value', id: 'token-issued-value', text: token });
    body.appendChild(el('h2', { text: t('tk.issued.title') }));
    body.appendChild(el('div', { class: 'notice notice-mock', role: 'alert', text: t('tk.issued.warn') }));
    body.appendChild(el('dl', { class: 'kv' },
      el('dt', { text: t('tk.col.name') }), el('dd', { text: item.name }),
      el('dt', { text: t('tk.col.role') }), el('dd', { text: t('tk.role.' + item.role) }),
      el('dt', { text: t('tk.col.expires') }), el('dd', { text: item.expires_at ? CP.fullTime(item.expires_at) : t('tk.never.expires') })));
    body.appendChild(el('div', { class: 'token-box' }, value, copyButton(token)));
    body.appendChild(el('p', { class: 'field-hint', text: t('tk.issued.usage') }));
    body.appendChild(el('pre', { class: 'token-usage', text: 'Authorization: Bearer ' + token }));
    var done = CP.$('token-issued-done');
    done.textContent = t('tk.issued.done');
    done.onclick = function () {
      // The token leaves the page with the dialog.
      CP.clear(body);
      dialog.close();
    };
    dialog.showModal();
  }

  function openForm() {
    var dialog = CP.$('token-form-dialog');
    var body = CP.$('token-form-body');
    CP.$('token-form-title').textContent = t('tk.form.title');
    CP.clear(body);

    var name = el('input', { id: 'tf-name', class: 'input', type: 'text', autocomplete: 'off', maxlength: '64' });
    var roles = ['viewer', 'admin'].map(function (role, index) {
      var radio = el('input', { type: 'radio', name: 'tf-role', id: 'tf-role-' + role, value: role });
      radio.checked = index === 0;
      return el('label', { class: 'check role-option', for: radio.id }, radio,
        el('span', null, el('span', { class: 'field-label', text: t('tk.role.' + role) }),
          el('span', { class: 'field-hint role-hint', text: t('tk.role.' + role + '.hint') })));
    });
    var expires = el('select', { id: 'tf-expires', class: 'input' },
      [['0', 'tk.form.expires.never'], ['7', 'tk.form.expires.7'], ['30', 'tk.form.expires.30'], ['90', 'tk.form.expires.90'], ['365', 'tk.form.expires.365']]
        .map(function (option) { return el('option', { value: option[0], text: t(option[1]) }); }));
    expires.value = '90';
    var result = el('div', { class: 'form-result', role: 'status', 'aria-live': 'polite' });
    var submit = el('button', { type: 'submit', class: 'btn btn-primary', text: t('tk.form.submit') });
    var show = function (message) {
      CP.clear(result);
      if (message) result.appendChild(el('div', { class: 'notice notice-error', text: message }));
    };

    var form = el('form', { class: 'channel-form', novalidate: true },
      el('div', { class: 'field' },
        el('label', { class: 'field-label', for: name.id, text: t('tk.form.name') }), name,
        el('p', { class: 'field-hint', text: t('tk.form.name.hint') })),
      el('div', { class: 'field' }, el('div', { class: 'field-label', text: t('tk.form.role') }), roles),
      el('div', { class: 'field' }, el('label', { class: 'field-label', for: expires.id, text: t('tk.form.expires') }), expires),
      result,
      el('div', { class: 'form-actions' },
        el('button', { type: 'button', class: 'btn', 'data-close': true, text: t('cancel') }), submit));

    form.addEventListener('submit', function (event) {
      event.preventDefault();
      var value = name.value.trim();
      if (!value) { show(t('tk.form.err.name')); name.focus(); return; }
      var days = Number(expires.value);
      var payload = {
        name: value,
        role: form.querySelector('input[name="tf-role"]:checked').value,
        expires_at: days ? Math.floor(Date.now() / 1000) + days * 86400 : 0
      };
      submit.disabled = true;
      submit.textContent = t('tk.form.submitting');
      CP.api('POST', '/api/tokens', payload).then(function (data) {
        dialog.close();
        showIssued(data.token, data.item);
        load();
      }, function (error) {
        if (error.status !== 401) show(error.message);
        submit.disabled = false;
        submit.textContent = t('tk.form.submit');
      });
    });
    body.appendChild(form);
    dialog.showModal();
    name.focus();
  }

  function confirmRevoke(token) {
    var dialog = CP.$('token-revoke-dialog');
    CP.$('token-revoke-title').textContent = t('tk.revoke.title', { name: token.name });
    CP.$('token-revoke-body').textContent = t('tk.revoke.body');
    var okButton = CP.$('token-revoke-ok');
    okButton.textContent = t('tk.revoke.ok');
    okButton.onclick = function () {
      dialog.close();
      CP.api('DELETE', '/api/tokens/' + encodeURIComponent(token.id)).then(function () {
        CP.toast(t('tk.revoked'));
        load();
      }, failed);
    };
    dialog.showModal();
  }

  var STATE_CLASS = { active: 's-pass', revoked: 's-pending', expired: 's-inconclusive' };

  function row(token) {
    var off = token.state !== 'active';
    var actions;
    if (off) {
      actions = el('span', { class: 'muted', text: '—' });
    } else if (token.current) {
      actions = el('span', { class: 'muted', title: t('tk.revoke.self'), text: t('tk.current') });
    } else {
      actions = el('button', { type: 'button', class: 'btn btn-small btn-danger', onclick: function () { confirmRevoke(token); }, text: t('tk.revoke') });
    }
    return el('tr', { class: off ? 'is-off' : '' },
      el('td', null,
        el('div', { class: 'ch-name', text: token.name }),
        el('div', { class: 'ch-id', text: token.created_by === 'config' ? t('tk.by.root') : t('tk.by', { name: token.created_by }) })),
      el('td', null, el('span', { class: 'badge ' + (token.role === 'admin' ? 's-inconclusive' : 's-na'), text: t('tk.role.' + token.role) })),
      el('td', null, el('span', { class: 'mono', text: token.hint })),
      el('td', null,
        el('span', { class: 'badge ' + STATE_CLASS[token.state], text: t('tk.state.' + token.state) }),
        token.current ? el('div', { class: 'ch-id', text: t('tk.current') }) : null,
        token.revoked_at ? el('div', { class: 'ch-id', title: CP.fullTime(token.revoked_at), text: t('tk.revoked.at', { time: CP.ago(token.revoked_at) }) }) : null),
      el('td', { title: CP.fullTime(token.created_at), text: CP.ago(token.created_at) }),
      el('td', { title: token.expires_at ? CP.fullTime(token.expires_at) : '', text: token.expires_at ? CP.fullTime(token.expires_at) : t('tk.never.expires') }),
      el('td', { title: token.last_used_at ? CP.fullTime(token.last_used_at) : '', text: token.last_used_at ? CP.ago(token.last_used_at) : t('tk.never.used') }),
      el('td', null, actions));
  }

  function render() {
    var main = CP.$('tokens');
    if (main.hidden) return;
    CP.clear(main);
    main.appendChild(el('div', { class: 'page-head' },
      el('div', null,
        el('h2', { class: 'page-title', text: t('tk.title') }),
        el('p', { class: 'page-intro', text: t('tk.intro') })),
      el('button', { type: 'button', class: 'btn btn-primary', onclick: openForm, text: t('tk.add') })));
    if (state.error) {
      main.appendChild(el('div', { class: 'notice notice-error', role: 'alert' },
        el('span', { text: t('err.load', { message: state.error }) }),
        el('button', { type: 'button', class: 'btn btn-small', onclick: load, text: t('retry') })));
    }
    main.appendChild(el('section', { class: 'card st-section token-root' },
      el('h3', { class: 'st-title', text: t('tk.root.title') }),
      el('p', { class: 'page-intro', text: t('tk.root.body') })));
    if (!state.tokens) {
      if (!state.error) main.appendChild(el('p', { class: 'empty', text: t('loading') }));
      return;
    }
    if (!state.tokens.length) {
      main.appendChild(el('p', { class: 'empty', text: t('tk.empty') }));
      return;
    }
    main.appendChild(el('div', { class: 'card' }, el('div', { class: 'table-scroll' }, el('table', { class: 'channels tokens' },
      el('thead', null, el('tr', null,
        ['tk.col.name', 'tk.col.role', 'tk.col.token', 'tk.col.state', 'tk.col.created', 'tk.col.expires', 'tk.col.used', 'tk.col.actions']
          .map(function (key) { return el('th', { text: t(key) }); }))),
      el('tbody', null, state.tokens.map(row))))));
  }

  // CP_showTokens is called when the tokens tab is opened or the language
  // changes.
  window.CP_showTokens = function (reload) {
    render();
    if (reload || !state.tokens) load();
  };
})();
