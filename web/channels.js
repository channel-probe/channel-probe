// The channel management page: the list of channels with their state, and
// turning one on or off or deleting it. The form to add or edit a channel is
// channel-form.js.
(function () {
  'use strict';

  var CP = window.CP;
  var t = CP.t, el = CP.el;
  var state = { channels: null, error: '', loading: false };

  function load() {
    state.loading = true;
    return CP.api('GET', '/api/channels').then(function (data) {
      state.channels = data.items || [];
      state.error = '';
    }, function (error) {
      if (error.status === 401) return;
      state.error = error.message;
    }).then(function () {
      state.loading = false;
      render();
    });
  }

  // What an action sends back to the service for a channel it only wants to
  // switch on or off: everything as it is stored, the key and headers left
  // out so they are kept.
  function bodyOf(channel, changes) {
    var body = {
      name: channel.name, base_url: channel.base_url, auth: channel.auth,
      anthropic_version: channel.anthropic_version, models: channel.models,
      cache: channel.cache, signature_check: channel.signature_check, disabled: channel.disabled
    };
    Object.keys(changes || {}).forEach(function (key) { body[key] = changes[key]; });
    return body;
  }

  function failed(error) {
    if (error.status === 401) return;
    CP.toast(t('ch.failed', { message: error.message }), true);
  }

  function setDisabled(channel, disabled) {
    CP.api('PUT', '/api/channels/' + encodeURIComponent(channel.id), bodyOf(channel, { disabled: disabled })).then(function () {
      CP.toast(t('ch.saved'));
      load();
    }, failed);
  }

  function confirmDelete(channel) {
    var dialog = CP.$('channel-delete-dialog');
    CP.$('channel-delete-title').textContent = t('ch.delete.title', { name: channel.name });
    CP.$('channel-delete-body').textContent = t('ch.delete.body');
    var okButton = CP.$('channel-delete-ok');
    okButton.textContent = t('ch.delete.ok');
    okButton.onclick = function () {
      dialog.close();
      CP.api('DELETE', '/api/channels/' + encodeURIComponent(channel.id)).then(function () {
        CP.toast(t('ch.deleted'));
        load();
      }, failed);
    };
    dialog.showModal();
  }

  function keyCell(channel) {
    if (channel.key_unreadable) {
      return el('span', { class: 'badge s-fail', title: t('ch.key.unreadable.title'), text: t('ch.key.unreadable') });
    }
    if (!channel.key_set) return el('span', { class: 'muted', text: t('ch.key.none') });
    return el('span', { class: 'mono', text: channel.key_hint || '••••' });
  }

  function optionsCell(channel) {
    var parts = [];
    if (!channel.cache) parts.push(el('span', { class: 'badge s-na', text: t('ch.opt.cache.off') }));
    if (channel.signature_check) parts.push(el('span', { class: 'badge s-na', text: t('ch.opt.signature') }));
    if (channel.header_names.length) {
      parts.push(el('span', { class: 'badge s-na', title: channel.header_names.join(', '), text: t('ch.opt.headers', { n: channel.header_names.length }) }));
    }
    return parts.length ? el('div', { class: 'ch-options' }, parts) : el('span', { class: 'muted', text: '—' });
  }

  function modelsCell(channel) {
    return el('div', { class: 'ch-models' }, channel.models.map(function (model) {
      return el('div', null,
        el('span', { class: 'mono', text: model.name }),
        model.upstream ? el('span', { class: 'ch-upstream', text: ' → ' + model.upstream }) : null);
    }));
  }

  function row(channel) {
    var off = channel.disabled || channel.key_unreadable;
    return el('tr', { class: off ? 'is-off' : '' },
      el('td', null,
        el('div', { class: 'ch-name', text: channel.name }),
        el('div', { class: 'ch-id', text: channel.id })),
      el('td', null,
        el('div', { class: 'mono ch-url', text: channel.base_url }),
        el('div', { class: 'ch-id', text: channel.auth === 'bearer' ? 'Authorization: Bearer' : 'x-api-key' })),
      el('td', null, keyCell(channel)),
      el('td', null, modelsCell(channel)),
      el('td', null, optionsCell(channel)),
      el('td', null,
        el('span', { class: 'badge ' + (off ? 's-pending' : 's-pass'), text: t(channel.disabled ? 'ch.disabled' : (channel.key_unreadable ? 'ch.key.unreadable' : 'ch.enabled')) }),
        el('div', { class: 'ch-id', title: CP.fullTime(channel.updated_at), text: t('ch.updated', { ago: CP.ago(channel.updated_at) }) })),
      el('td', null, el('div', { class: 'ch-actions' },
        el('button', { type: 'button', class: 'btn btn-small', onclick: function () { window.CP_openChannelForm(channel, load); }, text: t('ch.edit') }),
        el('button', { type: 'button', class: 'btn btn-small', onclick: function () { setDisabled(channel, !channel.disabled); }, text: t(channel.disabled ? 'ch.enable' : 'ch.disable') }),
        el('button', { type: 'button', class: 'btn btn-small btn-danger', onclick: function () { confirmDelete(channel); }, text: t('ch.delete') }))));
  }

  function render() {
    var main = CP.$('channels');
    if (main.hidden) return;
    CP.clear(main);
    main.appendChild(el('div', { class: 'page-head' },
      el('div', null,
        el('h2', { class: 'page-title', text: t('ch.title') }),
        el('p', { class: 'page-intro', text: t('ch.intro') })),
      el('button', { type: 'button', class: 'btn btn-primary', onclick: function () { window.CP_openChannelForm(null, load); }, text: t('ch.add') })));
    if (state.error) {
      main.appendChild(el('div', { class: 'notice notice-error', role: 'alert' },
        el('span', { text: t('err.load', { message: state.error }) }),
        el('button', { type: 'button', class: 'btn btn-small', onclick: load, text: t('retry') })));
    }
    if (!state.channels) {
      if (!state.error) main.appendChild(el('p', { class: 'empty', text: t('loading') }));
      return;
    }
    if (!state.channels.length) {
      main.appendChild(el('p', { class: 'empty', text: t('ch.empty') }));
      return;
    }
    main.appendChild(el('div', { class: 'card' }, el('div', { class: 'table-scroll' }, el('table', { class: 'channels' },
      el('thead', null, el('tr', null,
        ['ch.col.channel', 'ch.col.endpoint', 'ch.col.key', 'ch.col.models', 'ch.col.options', 'ch.col.state', 'ch.col.actions']
          .map(function (key) { return el('th', { text: t(key) }); }))),
      el('tbody', null, state.channels.map(row))))));
  }

  // CP_showChannels is called when the channels tab is opened or the
  // language changes.
  window.CP_showChannels = function (reload) {
    render();
    if (reload || !state.channels) load();
  };
})();
