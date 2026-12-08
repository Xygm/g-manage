package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestColabMultiCellExecutionRichImageAndRerun(t *testing.T) {
	mock := newMockColabServer(t)
	a, acc, h := setupColabRuntimeTestEnv(t, mock)

	// 1. 启动多单元格 Notebook：Cell 1 打印文本，Cell 2 渲染 Matplotlib PNG 图表
	rec := doColabReq(h, http.MethodPost, "/api/colab/sessions/start", map[string]any{
		"account_id":  acc.ID,
		"name":        "A100 多格训练本",
		"gpu":         "A100",
		"high_ram":    true,
		"mount_drive": false,
		"auto_resume": true,
		"cells": []map[string]any{
			{"id": "c1", "title": "单元格 1：初始化", "code": "x = 40\nprint('init ok')"},
			{"id": "c2", "title": "单元格 2：画图", "code": "plt.show()"},
		},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("start 失败 %d: %s", rec.Code, rec.Body.String())
	}

	running := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 2 && v.Cells[1].Status == colabCellDone
	})
	if running.Cells[0].ExecCount != 1 || running.Cells[1].ExecCount != 2 {
		t.Fatalf("顺序执行编号应为 [1],[2]，got [%d],[%d]", running.Cells[0].ExecCount, running.Cells[1].ExecCount)
	}
	if !strings.Contains(strings.Join(running.Cells[0].Outputs, "\n"), "init ok") {
		t.Fatalf("Cell 1 应捕获独立文本输出，got %v", running.Cells[0].Outputs)
	}
	if len(running.Cells[1].Images) != 1 || !strings.HasPrefix(running.Cells[1].Images[0], "data:image/png;base64,") {
		t.Fatalf("Cell 2 应捕获 Matplotlib PNG 图表，got %v", running.Cells[1].Images)
	}

	// 2. 运行中单独修改并重跑 Cell 2（不打断 A100 内核）
	rec = doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/run-cell", acc.ID), map[string]any{
		"cell_id": "c2",
		"code":    "print('rerun_cell_2')",
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("run-cell 失败 %d: %s", rec.Code, rec.Body.String())
	}
	afterRerun := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 2 && v.Cells[1].ExecCount == 3
	})
	if !strings.Contains(strings.Join(afterRerun.Cells[1].Outputs, "\n"), "rerun_cell_2") {
		t.Fatalf("Cell 2 重跑输出未更新，got %v", afterRerun.Cells[1].Outputs)
	}

	// 3. 验证 SQLite colab_sessions.cells_json 已持久化更新
	savedCfg, err := a.store.GetColabSessionConfigByAccount(acc.ID)
	if err != nil || len(savedCfg.Cells) != 2 || savedCfg.Cells[1].Code != "print('rerun_cell_2')" {
		t.Fatalf("数据库 cells_json 未持久化更新：cfg=%+v err=%v", savedCfg, err)
	}
}

func TestColabSingleCellAutoStartInterruptAndSafety(t *testing.T) {
	mock := newMockColabServer(t)
	_, acc, h := setupColabRuntimeTestEnv(t, mock)

	// 1. 保存高危穿透代码单元格应被拦截 400
	rec := doColabReq(h, http.MethodPut, fmt.Sprintf("/api/colab/sessions/%d/cells", acc.ID), map[string]any{
		"gpu": "A100",
		"cells": []map[string]any{
			{"id": "bad", "code": "!cloudflared tunnel --url http://localhost:8080"},
		},
	}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("高危代码单元格应返回 400，得到 %d", rec.Code)
	}

	// 2. 未连卡时直接点单格运行（官方 Colab 体验：自动开 A100 并仅运行该慢单元格），随后点击中断保卡
	rec = doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/run-cell", acc.ID), map[string]any{
		"cell_id":     "slow1",
		"gpu":         "A100",
		"mount_drive": false,
		"cells": []map[string]any{
			{"id": "slow1", "title": "长循环测试", "code": "time.sleep(99)"},
			{"id": "c2", "title": "不应执行", "code": "print('skip_me')"},
		},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("run-cell 自动开卡失败 %d: %s", rec.Code, rec.Body.String())
	}
	var startPayload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &startPayload)
	if startPayload["needs_auth"] != false {
		t.Fatalf("已授权账号不应要求二次授权，got %v", startPayload)
	}

	_ = waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.ActiveCellID == "slow1"
	})
	rec = doColabReq(h, http.MethodPost, fmt.Sprintf("/api/colab/sessions/%d/interrupt", acc.ID), map[string]any{}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("interrupt 失败 %d: %s", rec.Code, rec.Body.String())
	}

	afterInt := waitForSessionStatus(t, h, acc.ID, func(v ColabSessionView) bool {
		return v.Status == colabStatusRunning && len(v.Cells) == 2 && v.Cells[0].Status == colabCellError
	})
	if afterInt.Endpoint == "" {
		t.Fatal("中断单元格后应保留云端 A100 连接不掉卡")
	}
	if afterInt.Cells[1].ExecCount != 0 {
		t.Fatalf("单格运行不应执行第二个单元格，got exec_count=%d", afterInt.Cells[1].ExecCount)
	}
	mock.mu.Lock()
	intCnt := mock.interruptCount
	unassigned := len(mock.unassignedHistory)
	mock.mu.Unlock()
	if intCnt < 1 || unassigned != 0 {
		t.Fatalf("应调用内核 interrupt 且不触发 unassign，got interrupt=%d unassigned=%d", intCnt, unassigned)
	}
}

func TestShowColabWindowRouteAndCSRF(t *testing.T) {
	_, h := newColabTestApp(t)
	rec := doColabReq(h, http.MethodPost, "/api/ui/show-colab", map[string]any{"account_id": 1}, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺少 X-Requested-With 应返回 403，得到 %d", rec.Code)
	}
	rec = doColabReq(h, http.MethodPost, "/api/ui/show-colab", map[string]any{"account_id": 1}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("合法请求应返回 200，得到 %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Native bool `json:"native"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析 show-colab 响应失败: %v", err)
	}
	if resp.Native {
		t.Fatalf("无托盘句柄的单测环境应返回 native=false，got true")
	}
}
