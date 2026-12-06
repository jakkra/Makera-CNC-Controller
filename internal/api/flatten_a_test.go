package api

import (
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

func TestFlattenAAxisMeasuresConfirmRotatesOnceAndVerifies(t *testing.T) {
	srv, m, tracker, svc, _ := serverWithMachineState(t)
	settings := svc.UISettings()
	settings.Machine.Learned.LearnedAt = time.Now()
	settings.Machine.Learned.SoftEndstop = store.MachineSoftEndstopProfile{
		XMin: -100, XMax: 0, YMin: -100, YMax: 0, ZMin: -120, ZMax: 0,
	}
	if _, err := svc.SetUISettings(settings); err != nil {
		t.Fatal(err)
	}
	setStatus := func(a float64) {
		status := fmt.Sprintf("<Idle|MPos:-15,-5,-3,%g|WPos:0,0,90,%g|T:9999,0|S:0,10000,100>", a, a)
		m.SetStatus(status)
		tracker.ObserveStatusPayload(status)
	}
	setStatus(405)
	m.SetProbeContactState("Hold")
	m.SetProbeRotaryStep(0.0125)
	installSurface := func(rise, top float64) {
		surface := fmt.Sprintf(`solid plate
facet normal 0 0 1
outer loop
vertex 0 0 0
vertex 20 0 0
vertex 0 20 %g
endloop
endfacet
facet normal 0 0 1
outer loop
vertex 20 0 0
vertex 20 20 %g
vertex 0 20 %g
endloop
endfacet
endsolid plate`, rise, rise, rise)
		if err := m.LoadProbeModel("plate.stl", []byte(surface)); err != nil {
			t.Fatal(err)
		}
		x, y := -25.0, -20.0
		if _, err := m.SetModelPlacement(carveratest.ModelPlacementUpdate{XMinMM: &x, YMinMM: &y, TopZMM: &top}); err != nil {
			t.Fatal(err)
		}
	}
	installSurface(1.99, -36.9995)
	route := srv.URL + "/api/probe/flatten-a"
	request := map[string]any{
		"first":          map[string]float64{"x": -15, "y": -5, "z": -33, "tool": 9999},
		"second":         map[string]float64{"x": -15, "y": -15, "z": -34, "tool": 9999},
		"probe_depth_mm": 10,
	}
	postResult := func(url string, body any) service.FlattenAResult {
		t.Helper()
		resp := postJSON(t, url, body)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("flatten A response %d: %s", resp.StatusCode, raw)
		}
		var result service.FlattenAResult
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	measureOnly := []string{
		"G53 G0 Z-3.0000",
		"G53 G0 X-15.0000 Y-15.0000", "G38.3 Z-31.0000 F250.0000", "G38.3 Z-10.0000 F50.0000", "G53 G0 Z-3.0000",
		"G53 G0 X-15.0000 Y-5.0000", "G38.3 Z-30.0000 F250.0000", "G38.3 Z-10.0000 F50.0000", "G53 G0 Z-3.0000",
	}
	wantAngle := -5.6822
	before := postResult(route, request)
	if before.PlanID == "" || before.After != nil || before.ADegrees != 405 ||
		before.Before.LowZMM != -38.492 || before.Before.HighZMM != -37.497 ||
		math.Abs(before.Before.DeltaZMM-0.995) > 0.00001 || before.Before.SpanMM != 10 || before.Before.CorrectionDegrees != wantAngle {
		t.Fatalf("initial measurement = %+v", before)
	}
	if got := m.Gcodes(); !slices.Equal(got, measureOnly) {
		t.Fatalf("unconfirmed commands = %v, want %v", got, measureOnly)
	}

	// The fake model is stationary in its own frame. Substitute the surface
	// after rotation. The first G38.3 settles A 0.0053° off its planned value.
	installSurface(-0.04, -38)
	confirmed := postResult(route+"/apply", map[string]string{"plan_id": before.PlanID})
	if confirmed.PlanID != "" || confirmed.Before != before.Before ||
		confirmed.ADegrees != 399.3125 ||
		confirmed.After == nil || math.Abs(confirmed.After.DeltaZMM-(-0.02)) > 0.001 ||
		confirmed.After.CorrectionDegrees != 0.1146 {
		t.Fatalf("confirmed measurement = %+v, residual = %+v", confirmed, confirmed.After)
	}
	want := append(slices.Clone(measureOnly), "G53 G0 Z-3.0000", "$J A-5.6822 F0.0500")
	want = append(want,
		"G53 G0 X-15.0000 Y-15.0000", "G38.3 Z-32.4920 F250.0000", "G38.3 Z-10.0000 F50.0000", "G53 G0 Z-3.0000",
		"G53 G0 X-15.0000 Y-5.0000", "G38.3 Z-31.4970 F250.0000", "G38.3 Z-10.0000 F50.0000", "G53 G0 Z-3.0000",
	)
	if got := m.Gcodes(); !slices.Equal(got, want) {
		t.Fatalf("confirmed commands = %v, want %v", got, want)
	}
	if st := svc.Status(); st.MPos["z"] != -3 || st.WPos["z"] != 90 {
		t.Fatalf("machine did not return to Safe Z with work zero intact: %+v", st)
	}

	expectRejected := func(url string, body any, status int, message string) {
		t.Helper()
		resp := postJSON(t, url, body)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status || !strings.Contains(string(raw), message) {
			t.Fatalf("rejected response %d: %s", resp.StatusCode, raw)
		}
	}
	expectRejected(route+"/apply", map[string]string{"plan_id": before.PlanID}, http.StatusConflict, "no longer current")
	if got := m.Gcodes(); !slices.Equal(got, want) {
		t.Fatalf("repeated confirmation sent motion: %v", got[len(want):])
	}

	installSurface(2, -37)
	stale := postResult(route, request)
	prior := len(m.Gcodes())
	setStatus(406)
	expectRejected(route+"/apply", map[string]string{"plan_id": stale.PlanID}, http.StatusConflict, "A or the active probe has changed")
	if len(m.Gcodes()) != prior {
		t.Fatal("confirmation after an external A move sent motion")
	}

	request["probe_depth_mm"] = 1
	expectRejected(route, request, http.StatusConflict, "no contact within 1.0 mm from machine Z -34.000")
	wantMiss := []string{
		"G53 G0 Z-3.0000", "G53 G0 X-15.0000 Y-15.0000", "G38.3 Z-31.0000 F250.0000",
		"G38.3 Z-1.0000 F50.0000", "G53 G0 Z-3.0000",
	}
	if got := m.Gcodes()[prior:]; !slices.Equal(got, wantMiss) {
		t.Fatalf("missed surface commands = %v, want %v", got, wantMiss)
	}
	if st := svc.Status(); st.State != "Idle" || st.MPos["z"] != -3 {
		t.Fatalf("probe miss did not retract without alarm: %+v", st)
	}

	prior = len(m.Gcodes())
	request["second"].(map[string]float64)["z"] = -45
	expectRejected(route, request, http.StatusConflict, "contact before the saved Z")
	wantEarly := []string{
		"G53 G0 Z-3.0000", "G53 G0 X-15.0000 Y-15.0000", "G38.3 Z-42.0000 F250.0000", "G53 G0 Z-3.0000",
	}
	if got := m.Gcodes()[prior:]; !slices.Equal(got, wantEarly) {
		t.Fatalf("early contact commands = %v, want %v", got, wantEarly)
	}

	prior = len(m.Gcodes())
	setStatus(406.045)
	m.SetProbeRotaryStep(0.1)
	request["second"].(map[string]float64)["z"] = -34
	expectRejected(route, request, http.StatusServiceUnavailable, "reported A 406.0000°, expected 406.0450°")
	wantUnverified := []string{
		"G53 G0 Z-3.0000", "G53 G0 X-15.0000 Y-15.0000", "G38.3 Z-31.0000 F250.0000", "G53 G0 Z-3.0000",
	}
	if got := m.Gcodes()[prior:]; !slices.Equal(got, wantUnverified) {
		t.Fatalf("unverified approach commands = %v, want %v", got, wantUnverified)
	}
}
