package crawl

// daoDetailsAction 适配 blog.dao.js.cn：入口在 <details class="cert-badges"> 里，
// 收起状态下 .beian 为空；点击 summary 后 cert-badges.js 才异步拉取徽章 JSON 并注入
// <a href>。脚本等 details 出现 → 展开 → 轮询等待 .beian 里的链接（最多约 15s）。
const daoDetailsAction = `(async () => {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  let d = null;
  for (let i = 0; i < 15 && !d; i++) {
    d = document.querySelector('details.cert-badges');
    if (!d) await sleep(200);
  }
  if (!d) return [];
  // 不用 summary.click()：Obscura 下原生 click 不会切换 details；直接设 open 并派发 toggle，
  // 兼容本地 Chrome 与 Obscura。cert-badges.js 监听 details 的 toggle 事件加载徽章。
  if (!d.open) {
    d.open = true;
    d.dispatchEvent(new Event('toggle'));
  }
  const deadline = Date.now() + 15000;
  while (Date.now() < deadline) {
    const links = [...d.querySelectorAll('.beian a[href]')].map((a) => a.href);
    if (links.length > 0) return links;
    await sleep(200);
  }
  return [];
})()`
