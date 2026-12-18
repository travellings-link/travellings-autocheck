package crawl

import "time"

// siteActions 只做注册表：host -> 交互脚本与超时。
// 每个站点的脚本放在独立文件里，新增站点不碰渲染核心和引擎。
var siteActions = map[string]siteAction{
	"blog.awaae001.top": {script: awaaeMenuAction, timeout: 3 * time.Second},
	"blog.dao.js.cn":    {script: daoDetailsAction, timeout: 20 * time.Second},
	"www.ecylt.top":     {script: ecyltAction, timeout: 3 * time.Second},
	"ecylt.top":         {script: ecyltAction, timeout: 3 * time.Second},
	"y2k.numb.tech":     {script: y2kAction, timeout: 3 * time.Second},
	"sutdown.github.io": {script: sudownAction, timeout: 5 * time.Second},
}
