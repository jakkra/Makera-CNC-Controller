package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/carveratest"
	"github.com/uwin/cnc-proxy/internal/service"
	"github.com/uwin/cnc-proxy/internal/store"
)

func setEdgeTravel(t *testing.T, svc *service.Service) {
	t.Helper()
	settings := svc.UISettings()
	settings.Machine.Learned.LearnedAt = time.Now()
	settings.Machine.Learned.SoftEndstop = store.MachineSoftEndstopProfile{
		XMin: -100, XMax: 0, YMin: -100, YMax: 0, ZMin: -120, ZMax: 0,
	}
	if _, err := svc.SetUISettings(settings); err != nil {
		t.Fatal(err)
	}
}

// Use real simulated contacts against a 10 mm block. Overriding PRB alone
// would not exercise the machine position or a nonzero starting work offset.
func loadEdgeBlock(t *testing.T, m *carveratest.FakeMachine) {
	t.Helper()
	var model strings.Builder
	model.WriteString("solid block\n")
	vertices := []string{"0 0 0", "10 0 0", "10 10 0", "0 10 0", "0 0 10", "10 0 10", "10 10 10", "0 10 10"}
	for _, face := range [][4]int{{0, 1, 2, 3}, {4, 5, 6, 7}, {0, 1, 5, 4}, {1, 2, 6, 5}, {2, 3, 7, 6}, {3, 0, 4, 7}} {
		for i := 1; i <= 2; i++ {
			fmt.Fprintf(&model, "facet normal 0 0 0\nouter loop\nvertex %s\nvertex %s\nvertex %s\nendloop\nendfacet\n",
				vertices[face[0]], vertices[face[i]], vertices[face[i+1]])
		}
	}
	model.WriteString("endsolid block\n")
	if err := m.LoadProbeModel("block.stl", []byte(model.String())); err != nil {
		t.Fatal(err)
	}
	lo, top := -25.0, -10.0
	if _, err := m.SetModelPlacement(carveratest.ModelPlacementUpdate{XMinMM: &lo, YMinMM: &lo, TopZMM: &top}); err != nil {
		t.Fatal(err)
	}
}

func TestProbeEdgeZeroRetractsThenSetsOnlySelectedAxis(t *testing.T) {
	for _, tc := range []struct {
		axis             string
		sign             int
		x, y, edge, work float64
		tool             string
	}{
		{"x", 1, -30, -20, -23.8275, -6.1725, "9999,0"},
		{"x", -1, -10, -20, -16.1725, 6.1725, "999990,0|R:0|G:0"},
		{"y", 1, -20, -30, -23.8275, -6.1725, "999991,0|R:0|G:1"},
		{"y", -1, -20, -10, -16.1725, 6.1725, "9999,0"},
	} {
		t.Run(fmt.Sprintf("%s%+d", tc.axis, tc.sign), func(t *testing.T) {
			srv, m, tracker, svc, _ := serverWithMachineState(t)
			setEdgeTravel(t, svc)
			status := fmt.Sprintf("<Idle|MPos:%g,%g,-15,45|WPos:3.125,-7.75,8,12|C:2,4,0,1|S:0,12000,100|T:%s>", tc.x, tc.y, tc.tool)
			m.SetStatus(status)
			tracker.ObserveStatusPayload(status)
			loadEdgeBlock(t, m)
			if tc.sign < 0 {
				m.SetProbeContactState("Hold")
			}
			req := service.ProbeEdgeRequest{Axis: tc.axis, Direction: tc.sign, TravelMM: 8, TipDiameterMM: 2.345}
			resp := postJSON(t, srv.URL+"/api/probe/edge/zero", req)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("edge zero %d: %s, commands %v", resp.StatusCode, body, m.Gcodes())
			}
			var got service.ProbeEdgeResult
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			letter := strings.ToUpper(tc.axis)
			if !got.Verified || got.Axis != tc.axis || math.Abs(got.MachineEdgeMM-tc.edge) > 1e-6 ||
				got.MachinePoint[tc.axis] != got.MachineEdgeMM || !strings.Contains(got.Message, fmt.Sprintf("%s %.4f mm", letter, tc.edge)) {
				t.Fatalf("edge result = %+v", got)
			}
			st := svc.Status()
			if st.State != "Idle" || st.MPos["x"] != tc.x || st.MPos["y"] != tc.y || st.MPos["z"] != -15 || st.MPos["a"] != 45 {
				t.Fatalf("machine did not return to start: %v", st.MPos)
			}
			wantW := map[string]float64{"x": 3.125, "y": -7.75, "z": 8, "a": 12}
			wantW[tc.axis] = tc.work
			for axis, want := range wantW {
				if math.Abs(st.WPos[axis]-want) > 1e-4 {
					t.Fatalf("work coordinates = %v, want %v", st.WPos, wantW)
				}
			}
			want := []string{
				fmt.Sprintf("G38.2 %s%.4f F50", letter, float64(8*tc.sign)),
				fmt.Sprintf("G53 G0 %s%.4f", letter, st.MPos[tc.axis]),
				fmt.Sprintf("G10 L20 P0 %s%.4f", letter, tc.work),
			}
			if !slices.Equal(m.Gcodes(), want) {
				t.Fatalf("commands = %v, want %v", m.Gcodes(), want)
			}
		})
	}
}

func TestProbeEdgeZeroRejectsUnsafeSetupBeforeMotion(t *testing.T) {
	srv, m, tracker, svc, _ := serverWithMachineState(t)
	setEdgeTravel(t, svc)
	const fields = "<Idle|MPos:-30,-20,-15|WPos:4,3,2|"
	tracker.ObserveStatusPayload(fields + "T:9999,0>")
	req := service.ProbeEdgeRequest{Axis: "x", Direction: 1, TravelMM: 8, TipDiameterMM: 2}
	for _, status := range []string{
		fields + "T:0,0>", fields + "T:9999,0|C:2,4,1,1>", fields + "T:9999,0|S:100,100,100>",
		fields + "T:9999,0|G:0>", fields + "T:999990,0|R:15|G:0>", fields + "T:999990,0>",
		"<Idle|MPos:-30,-20,-15|T:9999,0>", "<Idle|MPos:-30,-20,-15|WPos:4,,2,15|T:9999,0>",
		"<Idle|MPos:-30,-20,-15|WPos:NaN,3,2,15|T:9999,0>", "<Run|MPos:-30,-20,-15|WPos:0,0,0|T:9999,0>",
	} {
		m.SetStatus(status)
		resp := postJSON(t, srv.URL+"/api/probe/edge/zero", req)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict && resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status %s returned HTTP %d", status, resp.StatusCode)
		}
	}
	m.SetStatus(fields + "T:9999,0>")
	req.TravelMM = 35
	resp := postJSON(t, srv.URL+"/api/probe/edge/zero", req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || len(m.Gcodes()) != 0 {
		t.Fatalf("unsafe probe: status %d, commands %v", resp.StatusCode, m.Gcodes())
	}
}

func TestProbeEdgeZeroRequiresContactRetractAndObservedOffset(t *testing.T) {
	for _, tc := range []struct {
		name, probe, reject string
		wantCommands        int
	}{
		{"miss", "[PRB:-22,-20,-15:0]", "", 1},
		{"off path", "[PRB:-22,-21,-15:1]", "", 1},
		{"wrong direction", "[PRB:-31,-20,-15:1]", "", 1},
		{"retract refused", "[PRB:-22,-20,-15:1]", "G53 G0 X-30.0000", 2},
		{"offset ignored", "[PRB:-22,-20,-15:1]", "G10 L20 P0 X-9.0000", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, m, tracker, svc, _ := serverWithMachineState(t)
			setEdgeTravel(t, svc)
			const status = "<Idle|MPos:-30,-20,-15|WPos:4,3,2|T:9999,0>"
			m.SetStatus(status)
			tracker.ObserveStatusPayload(status)
			m.SetGcodeReply("G38.2 X8.0000 F50", tc.probe)
			if tc.wantCommands == 2 {
				m.RejectGcode(tc.reject, "error: retract refused")
			} else if tc.wantCommands == 3 {
				m.RejectGcode(tc.reject, "ok") // accepted on the wire, no offset change
			}
			req := service.ProbeEdgeRequest{Axis: "x", Direction: 1, TravelMM: 8, TipDiameterMM: 2}
			resp := postJSON(t, srv.URL+"/api/probe/edge/zero", req)
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusConflict || len(m.Gcodes()) != tc.wantCommands || strings.Contains(string(body), `"verified":true`) {
				t.Fatalf("edge zero %d: %s, commands %v", resp.StatusCode, body, m.Gcodes())
			}
		})
	}
}

func TestProbeEdgeZeroRejectsIgnoredShortRetract(t *testing.T) {
	srv, m, tracker, svc, _ := serverWithMachineState(t)
	setEdgeTravel(t, svc)
	// Contact is only 0.04 mm away, inside the ordinary trace tolerance.
	const status = "<Idle|MPos:-25.04,-20,-15|WPos:4,3,2|T:9999,0>"
	m.SetStatus(status)
	tracker.ObserveStatusPayload(status)
	loadEdgeBlock(t, m)
	m.RejectGcode("G53 G0 X-25.0400", "ok")
	resp := postJSON(t, srv.URL+"/api/probe/edge/zero", service.ProbeEdgeRequest{
		Axis: "x", Direction: 1, TravelMM: 8, TipDiameterMM: 2,
	})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	want := []string{"G38.2 X8.0000 F50", "G53 G0 X-25.0400"}
	if resp.StatusCode != http.StatusConflict || !slices.Equal(m.Gcodes(), want) {
		t.Fatalf("ignored retract: HTTP %d, %s, commands %v", resp.StatusCode, body, m.Gcodes())
	}
}

func TestProbeEdgeZeroDoesNotQueueBehindJog(t *testing.T) {
	srv, m, tracker, svc := serverWithJogState(t, false)
	setEdgeTravel(t, svc)
	const status = "<Idle|MPos:-30,-20,-15|WPos:4,3,2|T:9999,0>"
	m.SetStatus(status)
	tracker.ObserveStatusPayload(status)
	c := dialWS(t, srv.URL)
	defer c.CloseNow()
	readWSEvent(t, c, "hello")
	writeWS(t, c, map[string]any{"type": "arm", "seq": 1})
	readWSEvent(t, c, "ack")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/probe/edge/zero", strings.NewReader(`{"axis":"x","direction":1,"travel_mm":8,"tip_diameter_mm":2}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp := do(t, req)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "machine in use") || len(m.Gcodes()) != 0 {
		t.Fatalf("busy jog: HTTP %d, %s, commands %v", resp.StatusCode, body, m.Gcodes())
	}
}
