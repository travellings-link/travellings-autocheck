package crawl

// awaaeMenuAction 适配 blog.awaae001.top 的终端风格导航：
// 入口「开往」藏在「跳转」二级菜单里，菜单项是 li[role=option]，不是 a[href]；
// 点击后通过 window.open("https://www.travellings.cn/go") 打开，DOM 中没有 href。
// 脚本打开菜单 → 进入跳转子菜单 → 点击开往，并临时接管 window.open 捕获真实 URL。
const awaaeMenuAction = `(async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const opened = [];
  const origOpen = window.open;
  window.open = function(url) { if (url) opened.push(String(url)); return null; };
  try {
    const trigger = document.querySelector('.nav-terminal-trigger');
    if (trigger && trigger.getAttribute('aria-expanded') !== 'true') { trigger.click(); await sleep(150); }
    const items = () => [...document.querySelectorAll('.nav-terminal-item')];
    const hasGo = () => items().some((e) => e.textContent.includes('开往'));
    if (!hasGo()) {
      const jump = items().find((e) => e.textContent.includes('跳转') && !e.textContent.includes('current'));
      if (jump) { jump.click(); await sleep(150); }
    }
    const go = items().find((e) => e.textContent.includes('开往'));
    if (go) { go.click(); await sleep(150); }
  } finally { window.open = origOpen; }
  return opened;
})()`
