package crawl

// ecyltAction 适配 www.ecylt.top（Discourse）：开往入口写在页面内嵌菜单配置 JSON
// 和底部 Travellings Check Bot 注释里，匿名首页没有渲染成 a[href]。
// 脚本从当前页面 HTML（含 JSON/注释）提取 travellings.cn 入口 URL。
const ecyltAction = `(async () => {
  const html = document.documentElement ? document.documentElement.innerHTML : '';
  const found = [...html.matchAll(/https?:\/\/(?:www\.)?travellings\.cn\/[a-z0-9-]+(?:\.html)?/gi)].map((m) => m[0]);
  return [...new Set(found)];
})()`
