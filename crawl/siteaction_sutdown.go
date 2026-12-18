package crawl

// sudownAction 适配 sudown.github.io：首页只有指向同源 /travelling/ 子页的链接，
// 开往入口（https://www.travellings.cn/go.html）在子页里。脚本抓取同源子页并提取入口 URL。
const sudownAction = `(async () => {
  const urls = [];
  for (const path of ['/travelling/', '/travelling/index.html']) {
    try {
      const text = await fetch(path).then((r) => r.text());
      const found = [...text.matchAll(/https?:\/\/(?:www\.)?travellings\.cn\/[a-z0-9-]+(?:\.[a-z]+)?/gi)].map((m) => m[0]);
      urls.push(...found);
    } catch (e) {}
  }
  return [...new Set(urls)];
})()`
