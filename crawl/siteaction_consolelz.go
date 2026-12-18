package crawl

// consolelzAction 适配 consolelz.github.io：入口是 main.js 动态插入的
// <div class="tra"><img ...><div>开往</div></div>，onclick 里调用
// window.open('https://www.travellings.cn/go.html')，DOM 中没有 <a href>。
// 脚本等 .tra 出现 → 临时接管 window.open → 点击 → 返回捕获到的 URL。
const consolelzAction = `(async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  let el = null;
  for (let i = 0; i < 20 && !el; i++) {
    el = document.querySelector('.tra');
    if (!el) await sleep(200);
  }
  if (!el) return [];
  const opened = [];
  const origOpen = window.open;
  window.open = function(url) { if (url) opened.push(String(url)); return null; };
  try {
    el.click();
    await sleep(150);
  } finally { window.open = origOpen; }
  return opened;
})()`
