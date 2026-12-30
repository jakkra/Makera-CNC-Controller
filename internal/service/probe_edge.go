package service

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/session"
)

type ProbeEdgeRequest struct {
	Axis          string  `json:"axis"`
	Direction     int     `json:"direction"`
	TravelMM      float64 `json:"travel_mm"`
	TipDiameterMM float64 `json:"tip_diameter_mm"`
}

const (
	community3DProbeMinToolID = 999990
	edgePositionToleranceMM   = 0.005
)

type ProbeEdgeResult struct {
	Axis          string             `json:"axis"`
	MachineEdgeMM float64            `json:"machine_edge_mm"`
	MachinePoint  machine.AxisValues `json:"machine_point"`
	Verified      bool               `json:"verified,omitempty"`
	Message       string             `json:"message,omitempty"`
}

// ProbeEdge takes a single lateral measurement with the probe already at
// contact height. It retracts along the same axis and leaves the work offset
// intact.
func (s *Service) ProbeEdge(req ProbeEdgeRequest) (ProbeEdgeResult, error) {
	return s.probeEdge(req, false)
}

// ProbeEdgeZero sets only the measured work axis, after a verified return.
// Keep this intent separate from angle measurements, which share ProbeEdge.
func (s *Service) ProbeEdgeZero(req ProbeEdgeRequest) (ProbeEdgeResult, error) {
	return s.probeEdge(req, true)
}

func (s *Service) probeEdge(req ProbeEdgeRequest, zero bool) (ProbeEdgeResult, error) {
	axis := strings.ToLower(req.Axis)
	if (axis != "x" && axis != "y") || (req.Direction != -1 && req.Direction != 1) {
		return ProbeEdgeResult{}, fmt.Errorf("%w: choose X+, X−, Y+ or Y−", ErrInvalidArgument)
	}
	if !finite(req.TravelMM) || req.TravelMM < 0.1 || req.TravelMM > 40 || !finite(req.TipDiameterMM) || req.TipDiameterMM < 0.01 || req.TipDiameterMM > 20 {
		return ProbeEdgeResult{}, fmt.Errorf("%w: travel must be 0.1–40 mm and tip diameter 0.01–20 mm", ErrInvalidArgument)
	}
	letter := strings.ToUpper(axis)
	delta := float64(req.Direction) * req.TravelMM
	var result ProbeEdgeResult
	err := s.arb.TryWithMachine(true, func(c *client.Conn) error {
		start, err := s.queryRecoveryStatus(c)
		if err != nil {
			return err
		}
		if start.State != machine.Idle {
			return session.ErrNotIdle
		}
		if err := checkEdgeProbeSetup(start); err != nil {
			return err
		}
		if !edgeHasXYZ(start.MPos) {
			return fmt.Errorf("%w: current machine XYZ are required to measure an edge", ErrProbeUnavailable)
		}
		if zero && !edgeHasXYZ(start.WPos) {
			return fmt.Errorf("%w: current work XYZ are required to verify the edge zero", ErrProbeUnavailable)
		}
		limits := s.store.UISettings().Machine.Learned.SoftEndstop
		lower, upper := limits.XMin, limits.XMax
		if axis == "y" {
			lower, upper = limits.YMin, limits.YMax
		}
		coordinate, ok := finiteAxisValue(start.MPos, axis)
		if !ok || !finite(lower) || !finite(upper) || lower >= upper {
			return fmt.Errorf("%w: current %s and learned travel limits are required", ErrProbeUnavailable, letter)
		}
		end := coordinate + delta
		if coordinate < lower || coordinate > upper || end < lower || end > upper {
			return fmt.Errorf("%w: probe travel exceeds learned %s limits", ErrInvalidArgument, letter)
		}

		// Makera's G38.2 uses delta_move even in absolute mode. Keep the
		// controller's distance mode intact throughout this transaction.
		out, err := s.sendProbeLine(c, fmt.Sprintf("G38.2 %s%.4f F50", letter, delta), true)
		if err != nil {
			return fmt.Errorf("%w: could not probe the %s edge: %w", ErrProbeUnavailable, letter, err)
		}
		contact, hit, err := parseProbeResult(out)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrProbeUnavailable, err)
		}
		if !hit {
			// G38.2 without contact halts the firmware with ALARM: Probe fail.
			return fmt.Errorf("%w: no %s edge found within %.1f mm. Check the machine for a probe alarm before continuing", ErrProbeUnavailable, letter, req.TravelMM)
		}
		touch, valid := finiteAxisValue(contact, axis)
		travel := (touch - coordinate) * float64(req.Direction)
		if !valid || travel <= 0 || travel > req.TravelMM+tracePositionTolerance {
			return fmt.Errorf("%w: no valid %s contact reported within the requested travel", ErrProbeUnavailable, letter)
		}
		for name, value := range contact {
			if name != axis && math.Abs(value-start.MPos[name]) > tracePositionTolerance {
				return fmt.Errorf("%w: contact is outside the requested %s probe path", ErrProbeUnavailable, letter)
			}
		}
		stopped, err := s.waitForPosition(c, contact, 4*time.Second, true)
		if err != nil {
			return fmt.Errorf("%w: could not verify the probe stopped at the reported contact: %v", ErrMachineStatusStale, err)
		}
		if _, err := s.sendProbeLine(c, fmt.Sprintf("G53 G0 %s%.4f", letter, coordinate), false); err != nil {
			return fmt.Errorf("%w: could not retract from the %s edge: %w", ErrProbeUnavailable, letter, err)
		}
		returned, err := s.waitTraceMotion(c, start.MPos, probeIdleTimeout)
		if err != nil {
			return fmt.Errorf("%w: probe contacted the edge, but the return to start could not be verified: %v", ErrMachineStatusStale, err)
		}
		// A nearby contact can itself be inside the normal trace tolerance.
		// Require observed movement away from it as well as a precise return.
		retracted := (stopped.MPos[axis] - returned.MPos[axis]) * float64(req.Direction)
		if retracted <= edgePositionToleranceMM || math.Abs(returned.MPos[axis]-coordinate) > edgePositionToleranceMM {
			return fmt.Errorf("%w: could not verify the probe retracted from the %s edge to its start", ErrProbeUnavailable, letter)
		}
		edge := touch + float64(req.Direction)*req.TipDiameterMM/2
		contact[axis] = edge
		result = ProbeEdgeResult{Axis: axis, MachineEdgeMM: edge, MachinePoint: contact}
		if zero {
			if err := s.setProbedEdgeZero(c, start, returned, axis, edge); err != nil {
				return err
			}
			result.Verified = true
			result.Message = fmt.Sprintf("Work %s zero verified at machine %s %.4f mm.", letter, letter, edge)
		}
		return nil
	})
	if errors.Is(err, session.ErrBusy) {
		return ProbeEdgeResult{}, fmt.Errorf("%w: machine in use; finish the current operation and disarm movement before probing", ErrProbeUnavailable)
	}
	return result, err
}

func checkEdgeProbeSetup(st machine.Status) error {
	if st.Tool == nil || !isLateralProbeTool(st.Tool.Active) {
		return fmt.Errorf("%w: active tool is %s; select the wired 3D Probe", ErrProbeUnavailable, toolStatusLabel(st.Tool))
	}
	if _, reported := st.Fields["C"]; reported && (st.Controller == nil || st.Controller.InchMode) {
		return fmt.Errorf("%w: switch the machine to millimeters before measuring an edge", ErrProbeUnavailable)
	}
	if _, reported := st.Fields["S"]; reported && (st.Spindle == nil || st.Spindle.CurrentRPM != 0) {
		return fmt.Errorf("%w: stop the spindle before probing an edge", ErrProbeUnavailable)
	}
	// Community rotates even relative G38 moves, including for stock T9999.
	_, communityWCS := st.Fields["G"]
	if raw, reported := st.Fields["R"]; reported || communityWCS || st.Tool.Active >= community3DProbeMinToolID {
		degrees, valid := parseMachineNumber(raw)
		if !valid {
			return fmt.Errorf("%w: current work coordinate rotation is unavailable", ErrProbeUnavailable)
		}
		if degrees != 0 {
			return fmt.Errorf("%w: clear the active work coordinate rotation before probing a machine-axis edge", ErrProbeUnavailable)
		}
	}
	return nil
}

func (s *Service) setProbedEdgeZero(c *client.Conn, start, returned machine.Status, axis string, edge float64) error {
	if err := checkEdgeProbeSetup(returned); err != nil {
		return err
	}
	if !edgeOffsetsMatch(start, returned, "", 0) {
		return fmt.Errorf("%w: probe or work offsets changed during measurement", ErrProbeUnavailable)
	}
	// L20 assigns a work coordinate to the current (retracted) position.
	// P0 addresses the active WCS. Specifying Z would reset the tool offset.
	letter := strings.ToUpper(axis)
	line := fmt.Sprintf("G10 L20 P0 %s%.4f", letter, returned.MPos[axis]-edge)
	if _, err := s.sendProbeLine(c, line, false); err != nil {
		return fmt.Errorf("%w: could not set work %s zero: %w", ErrProbeUnavailable, letter, err)
	}
	after, err := s.queryRecoveryStatus(c)
	if err != nil {
		return fmt.Errorf("%w: could not verify work %s zero: %w", ErrMachineStatusStale, letter, err)
	}
	if after.State != machine.Idle || !traceTargetReached(after.MPos, returned.MPos) || !edgeOffsetsMatch(start, after, axis, edge) {
		return fmt.Errorf("%w: work %s zero at the measured edge was not verified; check the work offsets", ErrProbeUnavailable, letter)
	}
	return nil
}

func edgeHasXYZ(values machine.AxisValues) bool {
	for _, name := range []string{"x", "y", "z"} {
		if _, ok := finiteAxisValue(values, name); !ok {
			return false
		}
	}
	return true
}

func edgeOffsetsMatch(start, actual machine.Status, axis string, edge float64) bool {
	if !edgeHasXYZ(start.WPos) || !edgeHasXYZ(actual.WPos) {
		return false
	}
	if actual.Tool == nil || actual.Tool.Active != start.Tool.Active || actual.Tool.Offset != start.Tool.Offset ||
		actual.Fields["G"] != start.Fields["G"] || actual.Fields["R"] != start.Fields["R"] {
		return false
	}
	for name, work := range start.WPos {
		m, ok := finiteAxisValue(actual.MPos, name)
		w, wok := finiteAxisValue(actual.WPos, name)
		initial, had := finiteAxisValue(start.MPos, name)
		want := initial - work
		if name == axis {
			want = edge
		}
		if !ok || !wok || !had || math.Abs(m-w-want) > edgePositionToleranceMM {
			return false
		}
	}
	return true
}

// The community firmware recognizes the stock Z1 tool number as well as
// its own 3D probe range. Both report straight probe contacts in machine axes.
func isLateralProbeTool(id int) bool {
	return id == ToolID3DProbe || id >= community3DProbeMinToolID
}
