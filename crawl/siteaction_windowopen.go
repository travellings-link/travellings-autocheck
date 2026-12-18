package crawl

import (
	"context"
	"time"
)

// genericWindowOpenAction 适配一类常见写法：入口不是 a[href]，而是页面上
// 一个可见、可点击、文本/标题/图片 alt 含「开往」或 travellings 的元素，
// 点击处理函数里调用 window.open(<开往入口>)。
//
// 只点击小尺寸文本匹配的候选元素（避免点到包含整段文字的容器），并临时接管
// window.open 捕获真实 URL；不做多级菜单展开（那是站点显式规则的职责）。
const genericWindowOpenAction = `(async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const opened = [];
  const origOpen = window.open;
  window.open = function(url) { if (url) opened.push(String(url)); return null; };
  try {
    // 先静态提取 onclick / data-url / data-href / javascript: href 里的 URL：
    // 有些站点点击后先弹确认框，最终 URL 已经写在 onclick 属性里（如 satinau.cn），
    // 不需要真的点开弹窗/二次确认。
    const attrUrls = [];
    const attrSel = '[onclick],[data-url],[data-href],[data-travel-url],[href]';
    for (const el of document.querySelectorAll(attrSel)) {
      for (const attr of ['onclick', 'data-url', 'data-href', 'data-travel-url', 'href']) {
        const val = el.getAttribute(attr) || '';
        for (const m of val.matchAll(/https?:\/\/[^\s"'<>]+/g)) attrUrls.push(m[0]);
        // data-url / data-href 里可能是 Base64（如 Hexo 主题的 exturl 写法）。
        if (attr.startsWith('data-')) {
          const b64 = val.trim();
          if (b64 && /^[A-Za-z0-9+/_=-]+$/.test(b64)) {
            try {
              const norm = b64.replace(/-/g, '+').replace(/_/g, '/').replace(/=+$/, '');
              const decoded = atob(norm + '='.repeat((4 - norm.length % 4) % 4));
              if (/^https?:\/\//.test(decoded)) attrUrls.push(decoded);
            } catch (e) {}
          }
        }
      }
    }
    if (attrUrls.some((u) => /travellings/i.test(u))) return [...new Set(attrUrls)];
    const visible = (el) => {
      const r = el.getBoundingClientRect();
      if (r.width <= 0 || r.height <= 0) return false;
      const s = getComputedStyle(el);
      return s.display !== 'none' && s.visibility !== 'hidden' && s.opacity !== '0';
    };
    const clickable = (el) => {
      if (el.tagName === 'BUTTON') return true;
      if (typeof el.onclick === 'function') return true;
      if (el.getAttribute('title') || el.getAttribute('aria-label')) return true;
      const role = (el.getAttribute('role') || '').toLowerCase();
      if (['button', 'option', 'menuitem', 'link'].includes(role)) return true;
      return getComputedStyle(el).cursor === 'pointer';
    };
    const realAnchor = (el) => {
      const a = el.closest('a[href]');
      if (!a) return false;
      const href = (a.getAttribute('href') || '').trim();
      return href !== '' && href !== '#' && !href.toLowerCase().startsWith('javascript:');
    };
    const matched = (el) => {
      const text = (el.innerText || el.textContent || '').trim();
      const attrs = (el.getAttribute('title') || '') + ' ' + (el.getAttribute('aria-label') || '');
      const alts = [...el.querySelectorAll('img[alt]')].map((i) => i.getAttribute('alt') || '').join(' ');
      const hay = (text + ' ' + attrs + ' ' + alts).toLowerCase();
      if (!hay.includes('开往') && !hay.includes('travelling')) return false;
      return text.length <= 80;
    };
    // 真实 <a href> 已由常规扫描覆盖；点它会触发浏览器新标签页/导航，必须排除。
    const all = [...document.querySelectorAll('body *')].filter((el) => matched(el) && visible(el) && clickable(el) && !realAnchor(el));
    // 只点最内层候选，避免父子元素重复点击。
    const candidates = all.filter((el) => !all.some((other) => other !== el && el.contains(other)));
    for (const el of candidates.slice(0, 3)) {
      el.click();
      await sleep(150);
    }
  } finally {
    window.open = origOpen;
  }
  return [...new Set([...attrUrls, ...opened])];
})()`

// runGenericWindowOpenAction 在所有站点上作为通用兜底执行（常规 a[href] 与站点
// 显式适配都没命中时）。失败只记日志、返回空。
func runGenericWindowOpenAction(ctx context.Context, pageURL string) []string {
	return runActionScript(ctx, pageURL, genericWindowOpenAction, 5*time.Second)
}
