// Text of the supplier grouping of the board, added to the tables of i18n.js.
(function () {
  'use strict';

  var zh = {
    'group.label': '汇总维度',
    'group.model': '按模型',
    'group.supplier': '按供应商',
    'counts.models': '{n} 个模型',
    'all.models': '全部模型（{n}）',
    'all.pass.models': '全部模型通过',
    'all.pass.models.partial': '已有结果的 {passed} 个模型全部通过，另有 {pending} 个待探测',
    'col.model': '模型',
    'tile.suppliers': '供应商',
    'tile.suppliers.sub': '{n} 个全部通过',
    'tile.failing.suppliers': '有失败的供应商'
  };

  var en = {
    'group.label': 'Group by',
    'group.model': 'By model',
    'group.supplier': 'By supplier',
    'counts.models': '{n} models',
    'counts.models.one': '{n} model',
    'all.models': 'All models ({n})',
    'all.pass.models': 'All models pass',
    'all.pass.models.partial': 'All {passed} models with results pass; {pending} more pending',
    'col.model': 'Model',
    'tile.suppliers': 'Suppliers',
    'tile.suppliers.sub': '{n} all passing',
    'tile.failing.suppliers': 'Suppliers with failures'
  };

  Object.keys(zh).forEach(function (key) { window.CP_I18N.zh.ui[key] = zh[key]; });
  Object.keys(en).forEach(function (key) { window.CP_I18N.en.ui[key] = en[key]; });
})();
