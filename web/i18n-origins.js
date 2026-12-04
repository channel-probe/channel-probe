// Text of the origin column of the board, added to the tables of i18n.js.
(function () {
  'use strict';

  var zh = {
    'col.origin': '来源',
    'origin.title': '按消息 ID 的形态判断。中转可以改写它，所以这是端点显示的来源，不是证明；有用的是它变了。',
    'origin.none': '还没有成功的探测',
    'origin.runs': '{name}：{n} 次，最近 {ago}',
    'origin.mixed.title': '这个时间窗内的探测由不同来源应答：',
    'run.origin': '来源'
  };
  var zhNames = {
    anthropic: 'Anthropic 官方',
    bedrock: 'AWS Bedrock',
    vertex: 'Google Vertex',
    other: '无法识别',
    mixed: '混合来源'
  };

  var en = {
    'col.origin': 'Origin',
    'origin.title': 'Told by the shape of the message id. A relay can rewrite it, so this is what the endpoint shows, not a proof; what matters is when it changes.',
    'origin.none': 'No answered probe yet',
    'origin.runs': '{name}: {n} runs, last {ago}',
    'origin.mixed.title': 'The probes of this window were answered by different origins:',
    'run.origin': 'Origin'
  };
  var enNames = {
    anthropic: 'Anthropic API',
    bedrock: 'AWS Bedrock',
    vertex: 'Google Vertex',
    other: 'Unknown',
    mixed: 'Mixed'
  };

  Object.keys(zh).forEach(function (key) { window.CP_I18N.zh.ui[key] = zh[key]; });
  Object.keys(en).forEach(function (key) { window.CP_I18N.en.ui[key] = en[key]; });
  window.CP_I18N.zh.origins = zhNames;
  window.CP_I18N.en.origins = enNames;
})();
