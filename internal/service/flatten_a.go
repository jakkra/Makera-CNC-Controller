package service

import (
	"crypto/rand"
	"fmt"
	"math"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/session"
	"github.com/uwin/cnc-proxy/internal/store"
)

const (
	flattenAMinCorrection  = 0.015 // Greater than the rotary arrival tolerance.
	flattenAPlanTolerance  = 0.002
	flattenAMaxDepthMM     = 90 // At 50 mm/min, completes within the probe reply timeout.
	flattenAPlanLifetime   = 5 * time.Minute
	flattenAProbeGapMM     = 3
	flattenAApproachFeed   = 250
	flattenAMeasureFeed    = 50
	flattenASettledTimeout = 5 * time.Second
)

type FlattenAPoint struct {
	X    *float64 `json:"x"`
	Y    *float64 `json:"y"`
	Z    *float64 `json:"z"`
	Tool *int     `json:"tool"`
}

type FlattenARequest struct {
	First   FlattenAPoint `json:"first"`
	Second  FlattenAPoint `json:"second"`
	DepthMM float64       `json:"probe_depth_mm"`
}

type FlattenAMeasurement struct {
	LowZMM            float64 `json:"low_z_mm"`
	HighZMM           float64 `json:"high_z_mm"`
	SpanMM            float64 `json:"span_mm"`
	DeltaZMM          float64 `json:"delta_z_mm"`
	CorrectionDegrees float64 `json:"correction_degrees"`
}

type FlattenAResult struct {
	Before   FlattenAMeasurement  `json:"before"`
	After    *FlattenAMeasurement `json:"after,omitempty"`
	PlanID   string               `json:"plan_id,omitempty"`
	ADegrees float64              `json:"a_degrees"`
}

type flattenAProbe struct {
	points  [2]store.XYPoint
	startZ  [2]float64
	safeZMM float64
	depthMM float64
}

type flattenAPlan struct {
	probe  flattenAProbe
	result FlattenAResult
	tool   machine.ToolStatus
	until  time.Time
}

func (s *Service) MeasureFlattenA(req FlattenARequest) (FlattenAResult, error) {
	if req.First.X == nil || req.First.Y == nil || req.First.Z == nil || req.First.Tool == nil ||
		req.Second.X == nil || req.Second.Y == nil || req.Second.Z == nil || req.Second.Tool == nil {
		return FlattenAResult{}, fmt.Errorf("%w: save two XYZ positions with the fitted probe", ErrInvalidArgument)
	}
	first := store.XYPoint{X: *req.First.X, Y: *req.First.Y}
	second := store.XYPoint{X: *req.Second.X, Y: *req.Second.Y}
	if !finite(first.X) || !finite(first.Y) || !finite(second.X) || !finite(second.Y) ||
		math.Abs(first.X-second.X) > tracePositionTolerance || math.Abs(first.Y-second.Y) < 1 {
		return FlattenAResult{}, fmt.Errorf("%w: select points at the same X and at least 1 mm apart in Y", ErrInvalidArgument)
	}
	if !finite(req.DepthMM) || req.DepthMM < 0.1 || req.DepthMM > flattenAMaxDepthMM {
		return FlattenAResult{}, fmt.Errorf("%w: probe travel must be 0.1–%d mm", ErrInvalidArgument, flattenAMaxDepthMM)
	}
	startZ := [2]float64{*req.First.Z, *req.Second.Z}
	if first.Y > second.Y {
		first, second = second, first
		startZ[0], startZ[1] = startZ[1], startZ[0]
	}

	var result FlattenAResult
	err := s.arb.WithMachine(true, func(c *client.Conn) error {
		s.flattenAPlan = nil
		st, a, err := s.flattenAStatus(c)
		if err != nil {
			return err
		}
		if *req.First.Tool != st.Tool.Active || *req.Second.Tool != st.Tool.Active {
			return fmt.Errorf("%w: re-save both positions with the active probe fitted", ErrProbeUnavailable)
		}
		settings := s.store.UISettings().Machine
		probe := flattenAProbe{
			points:  [2]store.XYPoint{first, second},
			startZ:  startZ,
			safeZMM: clampSafeZMM(settings.SafeZMM, settings.Learned),
			depthMM: req.DepthMM,
		}
		limits := settings.Learned.SoftEndstop
		if err := probe.validateTravel(limits); err != nil {
			return err
		}
		if err := s.moveFlattenAZ(c, probe.safeZMM, a, "Safe Z"); err != nil {
			return err
		}
		measurement, settledA, err := s.sampleFlattenA(c, probe, a, limits.ZMin, false)
		if err != nil {
			return err
		}
		result = FlattenAResult{Before: measurement, ADegrees: settledA}
		if math.Abs(measurement.CorrectionDegrees) >= flattenAMinCorrection {
			result.PlanID = rand.Text()
			s.flattenAPlan = &flattenAPlan{probe: probe, result: result, tool: *st.Tool, until: time.Now().Add(flattenAPlanLifetime)}
		}
		return nil
	})
	return result, err
}

func (s *Service) ApplyFlattenA(planID string) (FlattenAResult, error) {
	if planID == "" {
		return FlattenAResult{}, fmt.Errorf("%w: the measured correction is required", ErrInvalidArgument)
	}
	var result FlattenAResult
	err := s.arb.WithMachine(true, func(c *client.Conn) error {
		plan := s.flattenAPlan
		if plan == nil || plan.result.PlanID != planID || time.Now().After(plan.until) {
			return fmt.Errorf("%w: correction is no longer current; measure the two points again", ErrProbeUnavailable)
		}
		// Consume the plan before any motion. A lost reply or repeated POST
		// must never apply a relative rotary move twice.
		s.flattenAPlan = nil
		st, a, err := s.flattenAStatus(c)
		if err != nil {
			return err
		}
		if math.Abs(a-plan.result.ADegrees) > flattenAPlanTolerance ||
			st.Tool.Active != plan.tool.Active || st.Tool.Offset != plan.tool.Offset {
			return fmt.Errorf("%w: A or the active probe has changed; measure the two points again", ErrProbeUnavailable)
		}
		settings := s.store.UISettings().Machine
		if plan.probe.safeZMM != clampSafeZMM(settings.SafeZMM, settings.Learned) {
			return fmt.Errorf("%w: Safe Z has changed; measure the two points again", ErrProbeUnavailable)
		}
		probe := plan.probe
		probe.startZ = [2]float64{
			math.Min(probe.safeZMM, plan.result.Before.LowZMM+flattenAProbeGapMM),
			math.Min(probe.safeZMM, plan.result.Before.HighZMM+flattenAProbeGapMM),
		}
		limits := settings.Learned.SoftEndstop
		if err := probe.validateTravel(limits); err != nil {
			return err
		}
		if err := s.moveFlattenAZ(c, probe.safeZMM, a, "Safe Z"); err != nil {
			return err
		}
		delta := plan.result.Before.CorrectionDegrees
		// Match the existing relative A jog, without changing G90/G91.
		// The firmware interprets F as a fraction of its jog speed.
		if _, err := s.sendProbeLine(c, fmt.Sprintf("$J A%.4f F0.0500", delta), false); err != nil {
			return fmt.Errorf("%w: could not confirm the A-axis move: %w", ErrProbeUnavailable, err)
		}
		rotated, err := s.waitTraceMotion(c, machine.AxisValues{"a": a + delta, "z": probe.safeZMM}, probeIdleTimeout)
		if err != nil {
			return fmt.Errorf("%w: could not verify the A-axis move: %w", ErrMachineStatusStale, err)
		}
		observedA := rotated.MPos["a"]
		after, settledA, err := s.sampleFlattenA(c, probe, observedA, limits.ZMin, true)
		if err != nil {
			return fmt.Errorf("A moved to %.3f°, but verification probing failed: %w", observedA, err)
		}
		result = FlattenAResult{Before: plan.result.Before, After: &after, ADegrees: settledA}
		return nil
	})
	return result, err
}

func (s *Service) flattenAStatus(c *client.Conn) (machine.Status, float64, error) {
	st, err := s.queryRecoveryStatus(c)
	if err != nil {
		return st, 0, err
	}
	if st.State != machine.Idle {
		return st, 0, session.ErrNotIdle
	}
	a, ok := finiteAxisValue(st.MPos, "a")
	if !ok {
		return st, 0, fmt.Errorf("%w: machine does not report an A-axis position", ErrProbeUnavailable)
	}
	if st.Tool == nil || (st.Tool.Active != ToolIDProbe && !isLateralProbeTool(st.Tool.Active)) {
		return st, 0, fmt.Errorf("%w: active tool is %s", ErrProbeUnavailable, toolStatusLabel(st.Tool))
	}
	if st.Controller != nil && st.Controller.InchMode {
		return st, 0, fmt.Errorf("%w: switch the machine to millimeters before probing Z", ErrProbeUnavailable)
	}
	// The firmware retains the selected spindle speed even while Idle with
	// the spindle off. Only the observed speed says whether it is still turning.
	if st.Spindle != nil && st.Spindle.CurrentRPM != 0 {
		return st, 0, fmt.Errorf("%w: stop the spindle before probing", ErrProbeUnavailable)
	}
	return st, a, nil
}

func (p flattenAProbe) validateTravel(limits store.MachineSoftEndstopProfile) error {
	if limits.XMin >= limits.XMax || limits.YMin >= limits.YMax || limits.ZMin >= limits.ZMax {
		return fmt.Errorf("%w: learn the machine XYZ travel limits first", ErrProbeUnavailable)
	}
	if !finite(p.safeZMM) || p.safeZMM > limits.ZMax {
		return fmt.Errorf("%w: Safe Z is outside machine Z travel", ErrInvalidArgument)
	}
	for _, z := range p.startZ {
		if !finite(z) || z < limits.ZMin+2*tracePositionTolerance || z > p.safeZMM {
			return fmt.Errorf("%w: the probe start must be between the lower Z limit and Safe Z", ErrInvalidArgument)
		}
	}
	for _, point := range p.points {
		if point.X < limits.XMin || point.X > limits.XMax || point.Y < limits.YMin || point.Y > limits.YMax {
			return fmt.Errorf("%w: saved position is outside machine XY travel", ErrInvalidArgument)
		}
	}
	return nil
}

func (s *Service) moveFlattenAZ(c *client.Conn, z, a float64, where string) error {
	if _, err := s.sendProbeLine(c, fmt.Sprintf("G53 G0 Z%.4f", z), false); err != nil {
		return fmt.Errorf("%w: could not move to %s: %w", ErrProbeUnavailable, where, err)
	}
	if _, err := s.waitTraceMotion(c, machine.AxisValues{"z": z, "a": a}, probeIdleTimeout); err != nil {
		return fmt.Errorf("%w: could not verify %s: %w", ErrMachineStatusStale, where, err)
	}
	return nil
}

func (s *Service) sampleFlattenA(c *client.Conn, probe flattenAProbe, a, zMin float64, verifying bool) (FlattenAMeasurement, float64, error) {
	var contacts [2]machine.AxisValues
	for i, point := range probe.points {
		contact, err := s.touchFlattenA(c, probe, point, probe.startZ[i], a, zMin, verifying)
		if err != nil {
			return FlattenAMeasurement{}, 0, fmt.Errorf("probe at Y %.3f: %w", point.Y, err)
		}
		contacts[i] = contact
	}
	settled, err := s.waitTraceMotion(c, machine.AxisValues{"a": a, "z": probe.safeZMM}, flattenASettledTimeout)
	if err != nil {
		return FlattenAMeasurement{}, 0, fmt.Errorf("%w: could not read the settled A position: %w", ErrMachineStatusStale, err)
	}
	low, high := contacts[0], contacts[1]
	span := high["y"] - low["y"]
	drift := high["z"] - low["z"]
	// Positive A rotates machine +Y towards +Z. The correction is the
	// negative of the measured slope angle, regardless of selection order.
	correction := -math.Atan2(drift, span) * 180 / math.Pi
	return FlattenAMeasurement{
		LowZMM: low["z"], HighZMM: high["z"], SpanMM: span, DeltaZMM: drift,
		CorrectionDegrees: math.Round(correction*1e4) / 1e4,
	}, settled.MPos["a"], nil
}

func (s *Service) touchFlattenA(c *client.Conn, probe flattenAProbe, point store.XYPoint, startZ, a, zMin float64, verifying bool) (machine.AxisValues, error) {
	if _, err := s.sendProbeLine(c, fmt.Sprintf("G53 G0 X%.4f Y%.4f", point.X, point.Y), false); err != nil {
		return nil, fmt.Errorf("%w: could not move to the probe point: %w", ErrProbeUnavailable, err)
	}
	target := machine.AxisValues{"x": point.X, "y": point.Y, "z": probe.safeZMM, "a": a}
	if _, err := s.waitTraceMotion(c, target, probeIdleTimeout); err != nil {
		return nil, fmt.Errorf("%w: could not verify the position at Safe Z: %w", ErrMachineStatusStale, err)
	}
	// The probe is active during the vertical approach to the saved height.
	// Release it immediately after contact, then verify the retract.
	if probe.safeZMM-startZ >= 0.1 {
		contact, hit, err := s.probeFlattenAZ(c, target["z"], startZ, flattenAApproachFeed)
		if err != nil {
			return nil, fmt.Errorf("approach: %w", err)
		}
		pathOK := flattenAProbePathOK(contact, hit, target, startZ)
		if hit {
			retractZ := probe.safeZMM
			if verifying && pathOK {
				retractZ = math.Min(probe.safeZMM, contact["z"]+flattenAProbeGapMM)
			}
			if err := s.moveFlattenAZ(c, retractZ, a, "the retract position after approach contact"); err != nil {
				return nil, err
			}
			if !verifying {
				return nil, fmt.Errorf("%w: contact before the saved Z; re-save the position with the probe 3–5 mm above the face", ErrProbeUnavailable)
			}
			target["z"] = retractZ
		} else {
			target["z"] = startZ
			if pathOK {
				if err := s.verifyFlattenAApproach(c, target, probe.safeZMM); err != nil {
					return nil, err
				}
			}
		}
		if !pathOK {
			return nil, fmt.Errorf("%w: reported approach position is outside the requested probe path", ErrProbeUnavailable)
		}
	}
	endZ := math.Max(zMin+tracePositionTolerance, target["z"]-probe.depthMM)
	contact, hit, err := s.probeFlattenAZ(c, target["z"], endZ, flattenAMeasureFeed)
	if err != nil {
		return nil, err
	}
	if err := s.moveFlattenAZ(c, probe.safeZMM, a, "Safe Z"); err != nil {
		return nil, err
	}
	if !flattenAProbePathOK(contact, hit, target, endZ) {
		return nil, fmt.Errorf("%w: reported contact is outside the requested probe path", ErrProbeUnavailable)
	}
	if !hit {
		return nil, fmt.Errorf("%w: no contact within %.1f mm from machine Z %.3f; check the start height and Z search", ErrProbeUnavailable, target["z"]-endZ, target["z"])
	}
	return contact, nil
}

func (s *Service) verifyFlattenAApproach(c *client.Conn, target machine.AxisValues, safeZ float64) error {
	st, err := s.waitTraceMotion(c, target, flattenASettledTimeout)
	if err == nil {
		return nil
	}
	actualA, aOK := finiteAxisValue(st.MPos, "a")
	actualZ, zOK := finiteAxisValue(st.MPos, "z")
	if st.State == machine.Idle && time.Since(st.ObservedAt) <= time.Second && aOK && zOK {
		if actualZ < safeZ-tracePositionTolerance {
			if liftErr := s.moveFlattenAZ(c, safeZ, actualA, "Safe Z after an unverified probe approach"); liftErr != nil {
				return fmt.Errorf("%w: probe start could not be verified and the retract was not confirmed: %w", ErrMachineStatusStale, liftErr)
			}
		}
		return fmt.Errorf("%w: could not verify the probe start height; reported A %.4f°, expected %.4f°: %w",
			ErrMachineStatusStale, actualA, target["a"], err)
	}
	return fmt.Errorf("%w: could not verify the probe start height: %w", ErrMachineStatusStale, err)
}

func (s *Service) probeFlattenAZ(c *client.Conn, startZ, endZ float64, feed int) (machine.AxisValues, bool, error) {
	distance := startZ - endZ
	if distance < 0.05 {
		return nil, false, fmt.Errorf("%w: no probe travel remains above the machine Z limit", ErrProbeUnavailable)
	}
	// G38.3 reports contact or the end of travel without latching Probe fail.
	out, err := s.sendProbeLine(c, fmt.Sprintf("G38.3 Z-%.4f F%d.0000", distance, feed), true)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrProbeUnavailable, err)
	}
	return parseProbeResult(out)
}

func flattenAProbePathOK(contact machine.AxisValues, hit bool, start machine.AxisValues, endZ float64) bool {
	z := contact["z"]
	return traceTargetReached(contact, machine.AxisValues{"x": start["x"], "y": start["y"]}) &&
		z <= start["z"]+tracePositionTolerance && z >= endZ-tracePositionTolerance &&
		(hit || math.Abs(z-endZ) <= tracePositionTolerance)
}
