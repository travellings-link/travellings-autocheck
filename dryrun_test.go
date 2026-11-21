package main

import "testing"

// MS_DRY_RUN 是 unit 写死 --write 之后唯一的翻盘通道，边界值必须钉死：
// 运维写 MS_DRY_RUN=0 的意思显然是「关掉」，不能因为非空就当成演练。
func TestDryRunFromEnv(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"", false},    // 未设置：正常跑，照常写库
		{"0", false},   // 显式关闭
		{"1", true},    // 演练
		{"true", true}, // 别种写法，同样当开启
		{"yes", true},
	}
	for _, c := range cases {
		if got := dryRunFromEnv(c.val); got != c.want {
			t.Errorf("dryRunFromEnv(%q) = %v, want %v", c.val, got, c.want)
		}
	}
}
