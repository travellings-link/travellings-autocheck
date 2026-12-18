package crawl

import (
	"context"
	"time"
)

// genericScriptScanAction 是最后一层通用兜底：入口 URL 写在同一源 JS bundle 里，
// 但初始 DOM 没渲染成 a[href] 或可点击元素时，抓取已加载的同源脚本并提取
// travellings.cn / travellings.link / travellings.now.sh 入口 URL。
const genericScriptScanAction = `(async () => {
  const urls = [];
  const scripts = [...document.scripts].map((s) => s.src).filter((u) => {
    try { return new URL(u).origin === location.origin; } catch (e) { return false; }
  });
  for (const src of [...new Set(scripts)].slice(0, 30)) {
    try {
      const text = await fetch(src).then((r) => r.text());
      const matches = text.match(/https?:\/\/(?:www\.)?travellings\.(?:cn|link|now\.sh)(?:\/[a-z0-9-]+(?:\.[a-z]+)?)?/gi) || [];
      for (const m of matches) urls.push(m);
    } catch (e) {}
  }
  return [...new Set(urls)];
})()`

func runGenericScriptScanAction(ctx context.Context, pageURL string) []string {
	return runActionScript(ctx, pageURL, genericScriptScanAction, 8*time.Second)
}
