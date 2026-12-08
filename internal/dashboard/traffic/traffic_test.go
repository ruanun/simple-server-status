package traffic

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ruanun/simple-server-status/internal/dashboard/store"
)

var cst = time.FixedZone("CST", 8*3600)

type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

func newAcc(t *testing.T, at time.Time) (*Accumulator, *store.Store, *clock) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c := &clock{t: at}
	return New(st, c.Now), st, c
}

func mustAddS(t *testing.T, a *Accumulator, s Sample) {
	t.Helper()
	if err := a.Add(context.Background(), "s", 1, s); err != nil {
		t.Fatal(err)
	}
}

func mustAdd(t *testing.T, a *Accumulator, in, out uint64) {
	t.Helper()
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 100, InTotal: in, OutTotal: out})
}

func usage(t *testing.T, a *Accumulator) (int64, int64, string) {
	t.Helper()
	in, out, period, err := a.Usage(context.Background(), "s", 1)
	if err != nil {
		t.Fatal(err)
	}
	return in, out, period
}

func TestPeriodStart(t *testing.T) {
	cases := []struct {
		now  time.Time
		day  int
		want string
	}{
		{time.Date(2026, 3, 15, 10, 0, 0, 0, cst), 1, "2026-03-01"},
		{time.Date(2026, 3, 15, 10, 0, 0, 0, cst), 20, "2026-02-20"},
		{time.Date(2026, 1, 5, 0, 0, 0, 0, cst), 10, "2025-12-10"},
		{time.Date(2026, 3, 20, 0, 0, 0, 0, cst), 20, "2026-03-20"},
		{time.Date(2026, 3, 15, 0, 0, 0, 0, cst), 0, "2026-03-01"},
		{time.Date(2026, 3, 15, 0, 0, 0, 0, cst), 31, "2026-03-01"},
	}
	for _, c := range cases {
		if got := PeriodStart(c.now, c.day).Format("2006-01-02"); got != c.want {
			t.Errorf("PeriodStart(%v, %d) = %s，期望 %s", c.now, c.day, got, c.want)
		}
	}
}

func TestAddCountsDeltasAndBootIDReset(t *testing.T) {
	a, _, _ := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 1000, InTotal: 1000, OutTotal: 500}) // 首次上报只建立基线
	if in, out, period := usage(t, a); in != 0 || out != 0 || period != "2026-03-01" {
		t.Fatalf("首次上报后 = %d %d %s", in, out, period)
	}
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 1002, InTotal: 1600, OutTotal: 700})
	if in, out, _ := usage(t, a); in != 600 || out != 200 {
		t.Fatalf("增量错误: %d %d", in, out)
	}
	// 主机重启（BootID 变化），计数器归零后以新值为增量
	mustAddS(t, a, Sample{BootID: "boot-2", Uptime: 15, InTotal: 100, OutTotal: 50})
	if in, out, _ := usage(t, a); in != 700 || out != 250 {
		t.Fatalf("重启后应以新值为增量: %d %d", in, out)
	}
	// 短时间内再次重启且新计数大于上次基线（cur > last），BootID 变化仍应全额计入新开机以来的流量
	mustAddS(t, a, Sample{BootID: "boot-3", Uptime: 20, InTotal: 250, OutTotal: 90})
	if in, out, _ := usage(t, a); in != 950 || out != 340 {
		t.Fatalf("快速二次重启应按新开机累计值计入: %d %d", in, out)
	}
}

func TestAddSameBootIDDropDoesNotSpike(t *testing.T) {
	a, _, _ := newAcc(t, time.Date(2026, 12, 4, 0, 46, 0, 0, cst))
	// 复现 tx2 场景：主机运行 610 天未重启，累计 100GB / 86GB，虚拟网卡消失后总计数小幅回退
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 52_000_000, InTotal: 100_000_000_000, OutTotal: 86_000_000_000})
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 52_000_002, InTotal: 100_000_010_000, OutTotal: 86_000_005_000})
	// 同一 boot-1 下，入站与出站同时回退（如 ZeroTier 网卡消失）
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 52_000_004, InTotal: 97_000_000_000, OutTotal: 85_500_000_000})
	if in, out, _ := usage(t, a); in != 10_000 || out != 5_000 {
		t.Fatalf("未重启时计数回退不应误加历史总量: %d %d", in, out)
	}
	// 重建基线后后续正常增长应准确累加
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 52_000_006, InTotal: 97_000_020_000, OutTotal: 85_500_008_000})
	if in, out, _ := usage(t, a); in != 30_000 || out != 13_000 {
		t.Fatalf("重建基线后继续累加错误: %d %d", in, out)
	}
	// 复现 tx1 场景：同一 boot-1 下仅出站回退、入站仍在增长
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 52_000_008, InTotal: 97_005_020_000, OutTotal: 85_499_600_000})
	if in, out, _ := usage(t, a); in != 5_030_000 || out != 13_000 {
		t.Fatalf("单方向回退时另一方向应正常累加、回退方向记 0: %d %d", in, out)
	}
}

func TestAddWithoutBootIDUsesUptimeFallback(t *testing.T) {
	a, _, _ := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	// 模拟 FreeBSD 或旧版 Agent（BootID 为空）
	mustAddS(t, a, Sample{Uptime: 10_000, InTotal: 50_000_000, OutTotal: 40_000_000})
	mustAddS(t, a, Sample{Uptime: 10_002, InTotal: 50_001_000, OutTotal: 40_000_500})
	// Uptime 未回退但计数回退（虚拟网卡消失）：记 0 重建基线
	mustAddS(t, a, Sample{Uptime: 10_004, InTotal: 49_000_000, OutTotal: 39_500_000})
	if in, out, _ := usage(t, a); in != 1_000 || out != 500 {
		t.Fatalf("无 BootID 且 Uptime 未回退时不应误加总量: %d %d", in, out)
	}
	// NTP 校时导致 Uptime 轻微回退但计数仍在增长：正常按差值计算，不误加总量
	mustAddS(t, a, Sample{Uptime: 10_001, InTotal: 49_002_000, OutTotal: 39_501_000})
	if in, out, _ := usage(t, a); in != 3_000 || out != 1_500 {
		t.Fatalf("Uptime 轻微回退但计数增长应按差值累计: %d %d", in, out)
	}
	// 真正重启：Uptime 回退且计数归零 -> 按新值计入
	mustAddS(t, a, Sample{Uptime: 15, InTotal: 500, OutTotal: 300})
	if in, out, _ := usage(t, a); in != 3_500 || out != 1_800 {
		t.Fatalf("无 BootID 但 Uptime 回退且计数归零应计入新值: %d %d", in, out)
	}
}

func TestPeriodRollover(t *testing.T) {
	a, st, c := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAdd(t, a, 1000, 1000)
	mustAdd(t, a, 2000, 2000)
	c.t = time.Date(2026, 4, 1, 1, 0, 0, 0, cst)
	mustAdd(t, a, 2500, 2600)
	if in, out, period := usage(t, a); in != 500 || out != 600 || period != "2026-04-01" {
		t.Fatalf("新周期 = %d %d %s", in, out, period)
	}
	old, err := st.GetTraffic(context.Background(), "s", "2026-03-01")
	if err != nil || old.In != 1000 || old.Out != 1000 {
		t.Fatalf("旧周期应已保存: %+v %v", old, err)
	}
}

func TestFlushAndRestore(t *testing.T) {
	a, st, c := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 1000, InTotal: 1000, OutTotal: 500})
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 1002, InTotal: 1600, OutTotal: 700})
	if err := a.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := New(st, c.Now) // 模拟 Dashboard 重启
	if in, out, _ := usage(t, b); in != 600 || out != 200 {
		t.Fatalf("重启后应从数据库恢复: %d %d", in, out)
	}
	mustAddS(t, b, Sample{BootID: "boot-1", Uptime: 1010, InTotal: 1700, OutTotal: 800})
	if in, out, _ := usage(t, b); in != 700 || out != 300 {
		t.Fatalf("重启后应沿用基线继续累计: %d %d", in, out)
	}
	// Dashboard 重启且 Agent 升级排除虚拟网卡（同一 boot-1 但计数变小）：不应误加总量
	if err := b.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	d := New(st, c.Now)
	mustAddS(t, d, Sample{BootID: "boot-1", Uptime: 1020, InTotal: 1500, OutTotal: 600})
	if in, out, _ := usage(t, d); in != 700 || out != 300 {
		t.Fatalf("同一次开机计数回退不应累加: %d %d", in, out)
	}
	// Dashboard 停机期间主机真正重启（boot-1 -> boot-2）：应计入新开机后的流量
	if err := d.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := New(st, c.Now)
	mustAddS(t, e, Sample{BootID: "boot-2", Uptime: 15, InTotal: 200, OutTotal: 100})
	if in, out, _ := usage(t, e); in != 900 || out != 400 {
		t.Fatalf("跨 Dashboard 重启检测到 BootID 变化应计入新开机流量: %d %d", in, out)
	}
}

func TestUsageUnknownServer(t *testing.T) {
	a, _, _ := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	if in, out, _ := usage(t, a); in != 0 || out != 0 {
		t.Fatalf("未知服务器应为 0: %d %d", in, out)
	}
}

func mustAddF(t *testing.T, a *Accumulator, filterID string, in, out uint64) {
	t.Helper()
	mustAddS(t, a, Sample{FilterID: filterID, BootID: "boot-1", Uptime: 100, InTotal: in, OutTotal: out})
}

func TestAddSameFilterIDAccumulates(t *testing.T) {
	a, _, _ := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAddF(t, a, "f1", 1000, 500)
	mustAddF(t, a, "f1", 1600, 700)
	if in, out, _ := usage(t, a); in != 600 || out != 200 {
		t.Fatalf("同一过滤器应正常累加: %d %d", in, out)
	}
}

func TestAddFilterIDChangeRebuildsBaseline(t *testing.T) {
	a, _, _ := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAddF(t, a, "f1", 1000, 500)
	mustAddF(t, a, "f1", 1600, 700)
	// 过滤器缩小：计数变小，不应按计数器回退把新值整体计入
	mustAddF(t, a, "f2", 100, 50)
	if in, out, _ := usage(t, a); in != 600 || out != 200 {
		t.Fatalf("过滤器变化时不应累加: %d %d", in, out)
	}
	mustAddF(t, a, "f2", 150, 80)
	if in, out, _ := usage(t, a); in != 650 || out != 230 {
		t.Fatalf("过滤器变化后应以新基线继续累加: %d %d", in, out)
	}
	// 过滤器扩大：计数变大，不应把新网卡的历史流量计入
	mustAddF(t, a, "f3", 100000, 90000)
	if in, out, _ := usage(t, a); in != 650 || out != 230 {
		t.Fatalf("过滤器扩大时不应累加: %d %d", in, out)
	}
}

func TestAddEmptyEntryFilterIDAdoptsNew(t *testing.T) {
	a, st, c := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAddF(t, a, "f1", 1000, 500)
	mustAddF(t, a, "f1", 1600, 700)
	if err := a.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := New(st, c.Now) // 模拟 Dashboard 重启：内存条目的 filterID 为空
	mustAddF(t, b, "f1", 1700, 800)
	if in, out, _ := usage(t, b); in != 700 || out != 300 {
		t.Fatalf("条目 filterID 为空时应直接采用并正常累加: %d %d", in, out)
	}
	mustAddF(t, b, "f2", 10, 10)
	if in, out, _ := usage(t, b); in != 700 || out != 300 {
		t.Fatalf("采用 filterID 后再变化应只重建基线: %d %d", in, out)
	}
}

func TestFilterIDSurvivesPeriodRollover(t *testing.T) {
	a, _, c := newAcc(t, time.Date(2026, 3, 15, 12, 0, 0, 0, cst))
	mustAddF(t, a, "f1", 1000, 1000)
	c.t = time.Date(2026, 4, 1, 1, 0, 0, 0, cst)
	mustAddF(t, a, "f2", 50, 50)
	if in, out, _ := usage(t, a); in != 0 || out != 0 {
		t.Fatalf("跨周期且过滤器变化时不应累加: %d %d", in, out)
	}
}

func TestDailyTraffic(t *testing.T) {
	ctx := context.Background()
	a, _, c := newAcc(t, time.Date(2026, 9, 1, 23, 59, 0, 0, cst))
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 100, InTotal: 100, OutTotal: 100}) // 建立基线
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 102, InTotal: 300, OutTotal: 150}) // 9/1：+200 / +50
	c.t = time.Date(2026, 9, 2, 0, 1, 0, 0, cst)
	// 9/2 同一次开机内计数回退不应污染当日流量
	mustAddS(t, a, Sample{BootID: "boot-1", Uptime: 220, InTotal: 250, OutTotal: 140})
	// 9/2 主机重启（boot-2）：+50 / +10
	mustAddS(t, a, Sample{BootID: "boot-2", Uptime: 10, InTotal: 50, OutTotal: 10})
	want := []store.DailyTraffic{{Day: "2026-09-01", In: 200, Out: 50}, {Day: "2026-09-02", In: 50, Out: 10}, {Day: "2026-09-03", In: 0, Out: 0}}
	got, err := a.Daily(ctx, "s", "2026-09-01", "2026-09-03")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("未落库时 %+v %v", got, err)
	}
	if err := a.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ = a.Daily(ctx, "s", "2026-09-01", "2026-09-03"); !reflect.DeepEqual(got, want) {
		t.Fatalf("落库后 %+v", got)
	}
	mustAddS(t, a, Sample{BootID: "boot-2", Uptime: 12, InTotal: 60, OutTotal: 20}) // 9/2 再 +10 / +10，尚未落库
	got, _ = a.Daily(ctx, "s", "2026-09-02", "2026-09-02")
	if !reflect.DeepEqual(got, []store.DailyTraffic{{Day: "2026-09-02", In: 60, Out: 20}}) {
		t.Fatalf("合并未落库增量错误 %+v", got)
	}
}

func TestDailyIgnoresFilterChange(t *testing.T) {
	ctx := context.Background()
	a, _, _ := newAcc(t, time.Date(2026, 9, 1, 12, 0, 0, 0, cst))
	mustAddF(t, a, "f1", 100, 100)
	mustAddF(t, a, "f1", 200, 200)
	mustAddF(t, a, "f2", 5000, 5000) // 口径变化只重建基线
	got, _ := a.Daily(ctx, "s", "2026-09-01", "2026-09-01")
	if got[0].In != 100 || got[0].Out != 100 {
		t.Fatalf("口径变化不应计入每日流量 %+v", got)
	}
}

func TestDailyForgetAndCleanup(t *testing.T) {
	ctx := context.Background()
	a, st, _ := newAcc(t, time.Date(2026, 9, 1, 12, 0, 0, 0, cst))
	mustAdd(t, a, 100, 100)
	mustAdd(t, a, 200, 200)
	a.Forget("s")
	if got, _ := a.Daily(ctx, "s", "2026-09-01", "2026-09-01"); got[0].In != 0 {
		t.Fatalf("Forget 后不应保留未落库增量 %+v", got)
	}
	if err := st.AddTrafficDaily(ctx, []store.DailyDelta{{ServerID: "s", Day: "2025-01-01", In: 1}, {ServerID: "s", Day: "2026-08-31", In: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := a.CleanupDaily(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.QueryTrafficDaily(ctx, "s", "2000-01-01", "2099-12-31")
	if len(rows) != 1 || rows[0].Day != "2026-08-31" {
		t.Fatalf("应只清理 400 天前的数据 %+v", rows)
	}
}

func TestUsed(t *testing.T) {
	if Used("in", 3, 5) != 3 || Used("out", 3, 5) != 5 || Used("sum", 3, 5) != 8 || Used("", 3, 5) != 8 {
		t.Fatal("Used 计算错误")
	}
}
