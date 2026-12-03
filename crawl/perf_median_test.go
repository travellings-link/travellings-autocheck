package crawl

import "testing"

// 归并算法是纯函数，直接用构造数据钉住：中位数抗离群、缺失值不当 0、
// 平稳样本不触发补测、只有绝对差可观时才判不稳。
func TestMedianPerf(t *testing.T) {
	runs := []Perf{
		{GetMS: 100, FCPMS: 200, LCPMS: 300, LoadMS: 900, EntryMS: 250, DocStatus: 200},
		{GetMS: 120, FCPMS: 0, LCPMS: 320, LoadMS: 1200, EntryMS: 260},
		{GetMS: 5000, FCPMS: 220, LCPMS: 340, LoadMS: 950, EntryMS: 270},
	}
	got := MedianPerf(runs)
	if got.GetMS != 120 {
		t.Errorf("GetMS 中位数应为 120（5000 是离群值），实际 %d", got.GetMS)
	}
	// FCP 只有一个有效值，中位数就是它自己；缺失轮次不能当 0 拉低。
	if got.FCPMS != 200 && got.FCPMS != 220 {
		t.Errorf("FCPMS 应取有效值的中位，实际 %d", got.FCPMS)
	}
	if got.LoadMS != 950 {
		t.Errorf("LoadMS 中位数应为 950，实际 %d", got.LoadMS)
	}
	if got.DocStatus != 200 {
		t.Errorf("DocStatus 应取到确定值 200，实际 %d", got.DocStatus)
	}

	if zero := MedianPerf(nil); zero != (Perf{}) {
		t.Errorf("空输入应返回零值，实际 %+v", zero)
	}
	single := Perf{GetMS: 7}
	if one := MedianPerf([]Perf{single}); one != single {
		t.Errorf("单轮应原样返回，实际 %+v", one)
	}
}

func TestPerfUnstable(t *testing.T) {
	// 平稳：绝对差与相对差都在容差内。
	stable := []Perf{{LoadMS: 900}, {LoadMS: 950}, {LoadMS: 920}}
	if PerfUnstable(stable) {
		t.Error("平稳样本不该触发补测")
	}
	// 相对差大、绝对差也大 → 不稳。
	wild := []Perf{{LoadMS: 100}, {LoadMS: 900}, {LoadMS: 1000}}
	if !PerfUnstable(wild) {
		t.Error("极差 10x 应判不稳")
	}
	// 快站噪声：绝对差 40ms（< PerfNoiseMS），相对 2x 也不补测。
	noisy := []Perf{{LoadMS: 20}, {LoadMS: 60}, {LoadMS: 40}}
	if PerfUnstable(noisy) {
		t.Error("绝对差不显著时不该因相对差补测")
	}
	// 只有一个有效值时无从判断。
	if PerfUnstable([]Perf{{LoadMS: 100}, {}}) {
		t.Error("单值样本应视为稳定")
	}
}

// 离散度：极差取各轮最小/最大；没有有效值的字段保持 0。
func TestSpreadPerf(t *testing.T) {
	runs := []Perf{
		{GetMS: 100, FCPMS: 200, LoadMS: 900},
		{GetMS: 120, LoadMS: 1200},
		{GetMS: 5000, FCPMS: 220, LoadMS: 950},
	}
	sp := SpreadPerf(runs)
	if sp.GetMS != [2]int64{100, 5000} {
		t.Errorf("GetMS 极差应为 [100,5000]，实际 %v", sp.GetMS)
	}
	// 只有一轮有 FCP：极差是它自己，而非 [0,220]。
	if sp.FCPMS != [2]int64{200, 220} {
		t.Errorf("FCPMS 极差应只看有效值 [200,220]，实际 %v", sp.FCPMS)
	}
	if sp.LoadMS != [2]int64{900, 1200} {
		t.Errorf("LoadMS 极差应为 [900,1200]，实际 %v", sp.LoadMS)
	}
	if sp.EntryMS != [2]int64{0, 0} {
		t.Errorf("未采集的 EntryMS 应为零值，实际 %v", sp.EntryMS)
	}
	if empty := SpreadPerf(nil); empty != (PerfSpread{}) {
		t.Errorf("空输入应返回零值，实际 %+v", empty)
	}
}
