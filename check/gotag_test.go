package check

import "testing"

// 站点用哪种入口页，决定了要不要打 go 标签。判定为 RUN 只说明「找到了入口」——
// 入口有 10 种，只有默认的 go.html 才对应 tag=go。
func TestIsDefaultGoEntry(t *testing.T) {
	cases := []struct {
		evidence string
		want     bool
	}{
		// 默认跳转页的三种写法，归一化后等价
		{"https://www.travellings.cn/go.html", true},
		{"https://www.travellings.cn/go", true},
		{"https://www.travellings.cn/go/", true},
		{"http://travellings.cn/go.html", true},
		{"https://travellings.link", false},  // 该域不要求路径，但也没指明是 go 页
		{"https://travellings.now.sh", true}, // 旧版默认跳转页，作用等同 /go
		{"https://www.travellings.now.sh/", true},
		{"https://www.travellings.cn/", false}, // 主站根路径不是默认 go 页

		// 其余合法入口：都算出链合规，但不是默认页
		{"https://www.travellings.cn/train.html", false},
		{"https://www.travellings.cn/go-by-clouds.html", false},
		{"https://www.travellings.cn/go-robots.html", false},
		{"https://www.travellings.cn/coder-1024.html", false},
		{"https://www.travellings.cn/plain.html", false},

		// 跳转参数包装：解出真实目标后再判
		{"https://www.travellings.cn/go.html (via url=)", true},
		{"https://www.travellings.cn/go.html (via url=base64)", true},
		{"https://www.travellings.cn/train.html (via goto=)", false},

		// 非法/非开往域名
		{"", false},
		{"signature anzhiyu.totraveling()", false},
		{"https://evil.com/go.html", false},
	}
	for _, c := range cases {
		if got := IsDefaultGoEntry(c.evidence); got != c.want {
			t.Errorf("IsDefaultGoEntry(%q) = %v, 期望 %v", c.evidence, got, c.want)
		}
	}
}
