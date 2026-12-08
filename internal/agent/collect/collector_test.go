package collect

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	gnet "github.com/shirou/gopsutil/v4/net"
)

func TestCollectorSmoke(t *testing.T) {
	c := New(slog.New(slog.DiscardHandler))
	h := c.Static("test")
	if h.AgentVersion != "test" || h.CPUCores <= 0 || h.MemTotal == 0 || h.Arch == "" {
		t.Fatalf("静态信息异常: %+v", h)
	}
	r := c.Sample()
	if r.TS == 0 || r.Disks == nil {
		t.Fatalf("上报异常: %+v", r)
	}
	if r.NetInSpeed != 0 || r.NetOutSpeed != 0 {
		t.Fatal("首次采样的网速应为 0")
	}
}

func TestWarnRateLimited(t *testing.T) {
	var buf bytes.Buffer
	c := New(slog.New(slog.NewTextHandler(&buf, nil)))
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	c.warnf("cpu", errors.New("x"))
	c.warnf("cpu", errors.New("x"))
	now = now.Add(11 * time.Minute)
	c.warnf("cpu", errors.New("x"))
	if n := strings.Count(buf.String(), "采集失败"); n != 2 {
		t.Fatalf("期望 2 条告警，实际 %d:\n%s", n, buf.String())
	}
}

func TestSetFilterResetsNetBaseline(t *testing.T) {
	c := New(slog.New(slog.DiscardHandler))
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	c.Sample()
	if c.lastAt.IsZero() {
		t.Fatal("采样后应记录网速基线时间")
	}
	c.SetFilter(Filter{NICInclude: []string{"eth"}})
	if !c.lastAt.IsZero() {
		t.Fatal("SetFilter 变更网卡规则后应重置网速基线")
	}
	now = now.Add(2 * time.Second)
	if r := c.Sample(); r.NetInSpeed != 0 || r.NetOutSpeed != 0 {
		t.Fatalf("重置基线后的首次采样网速应为 0: %d %d", r.NetInSpeed, r.NetOutSpeed)
	}
	// 仅变更挂载点排除规则时不应重置网卡基线
	c.SetFilter(Filter{NICInclude: []string{"eth"}, MountExclude: []string{"/boot"}})
	if c.lastAt.IsZero() {
		t.Fatal("仅修改 mount_exclude 时不应重置网速基线")
	}
}

func TestSampleNetPerNICDelta(t *testing.T) {
	c := New(slog.New(slog.DiscardHandler))
	// 允许 eth0 与 custom0，模拟未被默认排除的动态虚拟网卡
	c.SetFilter(Filter{NICInclude: []string{"eth", "custom"}})
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }

	var stats []gnet.IOCountersStat
	var ioErr error
	c.netIO = func() ([]gnet.IOCountersStat, error) { return stats, ioErr }

	// 1. 首次采样：建立基线，总计为两张卡当前计数之和，速率为 0
	stats = []gnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 100_000, BytesSent: 80_000},
		{Name: "custom0", BytesRecv: 3_000, BytesSent: 500},
	}
	r := c.Sample()
	if r.NetInTotal != 103_000 || r.NetOutTotal != 80_500 || r.NetInSpeed != 0 || r.NetOutSpeed != 0 {
		t.Fatalf("首次采样异常: %+v", r)
	}

	// 2. 正常增长：两张卡各自增加
	now = now.Add(2 * time.Second)
	stats = []gnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 100_400, BytesSent: 80_200},
		{Name: "custom0", BytesRecv: 3_100, BytesSent: 600},
	}
	r = c.Sample()
	if r.NetInTotal != 103_500 || r.NetOutTotal != 80_800 || r.NetInSpeed != 250 || r.NetOutSpeed != 150 {
		t.Fatalf("正常增长异常: %+v", r)
	}

	// 3. custom0 突然消失（如服务重启销毁虚拟网卡）：总计不回退，eth0 的速率与增量不受影响
	now = now.Add(2 * time.Second)
	stats = []gnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 101_000, BytesSent: 80_400},
	}
	r = c.Sample()
	if r.NetInTotal != 104_100 || r.NetOutTotal != 81_000 || r.NetInSpeed != 300 || r.NetOutSpeed != 100 {
		t.Fatalf("虚拟网卡消失后应保持单调递增且速率准确: %+v", r)
	}

	// 4. custom0 重新出现（即便带有初始字节）：仅建立基线，不把初始值突增计入
	now = now.Add(2 * time.Second)
	stats = []gnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 101_200, BytesSent: 80_500},
		{Name: "custom0", BytesRecv: 9_999, BytesSent: 8_888},
	}
	r = c.Sample()
	if r.NetInTotal != 104_300 || r.NetOutTotal != 81_100 || r.NetInSpeed != 100 || r.NetOutSpeed != 50 {
		t.Fatalf("新出现的网卡只应建立基线: %+v", r)
	}

	// 5. custom0 在两次采样之间原地重建（同名但计数器归零）：只忽略该卡回退，eth0 正常计入
	now = now.Add(2 * time.Second)
	stats = []gnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 101_600, BytesSent: 80_700},
		{Name: "custom0", BytesRecv: 10, BytesSent: 20},
	}
	r = c.Sample()
	if r.NetInTotal != 104_700 || r.NetOutTotal != 81_300 || r.NetInSpeed != 200 || r.NetOutSpeed != 100 {
		t.Fatalf("单卡计数器原地回退不应影响总计数: %+v", r)
	}

	// 6. 下一拍 custom0 正常增长，按新基线继续累计
	now = now.Add(2 * time.Second)
	stats = []gnet.IOCountersStat{
		{Name: "eth0", BytesRecv: 101_600, BytesSent: 80_700},
		{Name: "custom0", BytesRecv: 110, BytesSent: 120},
	}
	r = c.Sample()
	if r.NetInTotal != 104_800 || r.NetOutTotal != 81_400 || r.NetInSpeed != 50 || r.NetOutSpeed != 50 {
		t.Fatalf("重建基线后应正常累计: %+v", r)
	}

	// 7. 临时采集失败：保留上次累计值而非上报 0
	now = now.Add(2 * time.Second)
	ioErr = errors.New("read failed")
	r = c.Sample()
	if r.NetInTotal != 104_800 || r.NetOutTotal != 81_400 || r.NetInSpeed != 0 || r.NetOutSpeed != 0 {
		t.Fatalf("采集失败时应保留上次累计值: %+v", r)
	}
}
