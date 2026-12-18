package crawl

// y2kAction 适配 y2k.numb.tech：开往入口是桌面图标 div.desktop-icon[title="开往"]，
// 点击处理函数通过 window.open 打开 https://www.travellings.cn/go.html。
const y2kAction = `(async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const el = document.querySelector('.desktop-icon[title="开往"]');
  if (!el) return [];
  const opened = [];
  const origOpen = window.open;
  window.open = function(url) { if (url) opened.push(String(url)); return null; };
  try {
    el.click();
    await sleep(200);
  } finally { window.open = origOpen; }
  if (opened.length > 0) return opened;
  // Obscura 下对 Vue 桌面图标的 click 可能不触发 window.open；退回读取同源脚本里的入口 URL。
  for (const s of [...document.scripts].map((x) => x.src).filter(Boolean)) {
    try {
      const text = await fetch(s).then((r) => r.text());
      const m = text.match(/https?:\/\/(?:www\.)?travellings\.cn\/[a-z0-9-]+(?:\.html)?/i);
      if (m) return [m[0]];
    } catch (e) {}
  }
  return opened;
})()`
