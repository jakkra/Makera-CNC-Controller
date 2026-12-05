package actioncam

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"strings"
	"time"
)

// ErrRecording is returned for a preview while the camera is capturing.
var ErrRecording = errors.New("camera is recording; a preview photo can be taken when it is stopped")

// ErrNoPreview is returned by Preview before any preview photo was taken.
var ErrNoPreview = errors.New("no preview photo yet")

// Preview is the latest preview photo.
type Preview struct {
	JPEG   []byte
	At     time.Time
	Folder string
	Name   string
}

// maxPreviewBytes bounds a full-size fallback download (HERO8 stills are
// about 4 MB).
const maxPreviewBytes = 16 << 20

// TakePreview takes one photo to show the framing and camera settings,
// then puts the camera back in the mode it was in. The photo stays on the
// SD card. It refuses while the camera is capturing.
func (m *Manager) TakePreview(ctx context.Context) error {
	if m == nil {
		return ErrNotConfigured
	}
	m.update(func(s *Snapshot) { s.Enabled = true })
	m.cmdMu.Lock()
	defer m.cmdMu.Unlock()
	err := m.previewLocked(ctx)
	m.recordError(err)
	return err
}

func (m *Manager) previewLocked(ctx context.Context) error {
	if err := m.ensureOnlineLocked(ctx); err != nil {
		return err
	}
	m.setAction("preview")
	defer m.setAction("")
	st, err := m.pollLocked(ctx)
	if err != nil {
		return err
	}
	if st.Busy() {
		return ErrRecording
	}
	c := m.cli()
	before, err := c.MediaList(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, f := range before {
		known[f.Folder+"/"+f.Name] = true
	}
	restore := st.Mode
	if st.Mode != ModePhoto {
		if err := c.SelectMode(ctx, ModePhoto); err != nil {
			return err
		}
		if _, err := m.waitModeLocked(ctx, ModePhoto); err != nil {
			return err
		}
	}
	shot := m.shootLocked(ctx, c, known)
	var restoreErr error
	if restore != "" && restore != ModePhoto {
		if restoreErr = c.SelectMode(ctx, restore); restoreErr == nil {
			_, restoreErr = m.waitModeLocked(ctx, restore)
		}
	}
	if shot.err != nil {
		return shot.err
	}
	at := m.cfg.Now()
	m.mu.Lock()
	m.preview = Preview{JPEG: shot.jpeg, At: at, Folder: shot.file.Folder, Name: shot.file.Name}
	m.mu.Unlock()
	m.update(func(s *Snapshot) { s.PreviewAt = &at })
	if restoreErr != nil {
		return fmt.Errorf("preview taken, but the camera did not return to %s: %w", restore, restoreErr)
	}
	return nil
}

type previewShot struct {
	jpeg []byte
	file MediaFile
	err  error
}

func (m *Manager) shootLocked(ctx context.Context, c *Client, known map[string]bool) previewShot {
	if err := c.Shutter(ctx, true); err != nil {
		if m.Snapshot().Transport != TransportUSB || c.WebcamExit(ctx) != nil {
			return previewShot{err: err}
		}
		if !sleepCtx(ctx, time.Second) {
			return previewShot{err: ctx.Err()}
		}
		if err := c.Shutter(ctx, true); err != nil {
			return previewShot{err: err}
		}
	}
	// The new file shows up in the media list once the camera has saved it.
	deadline := time.Now().Add(m.cfg.SettleTimeout)
	var file MediaFile
	for file.Name == "" {
		if files, err := c.MediaList(ctx); err == nil {
			for _, f := range files {
				if !known[f.Folder+"/"+f.Name] && strings.HasSuffix(strings.ToUpper(f.Name), ".JPG") {
					file = f
				}
			}
		}
		if file.Name != "" {
			break
		}
		if time.Now().After(deadline) {
			return previewShot{err: errors.New("camera took no photo (no new file on the SD card)")}
		}
		if !sleepCtx(ctx, m.cfg.SettleStep) {
			return previewShot{err: ctx.Err()}
		}
	}
	if _, err := m.waitLocked(ctx, "photo save", func(s CameraStatus) bool { return !s.Busy() }); err != nil {
		return previewShot{err: err}
	}
	// HERO8 Labs firmware answers gpMediaMetadata screennail requests with
	// 501 and its plain thumbnail is 160x120 (checked 2026-12-05), so fetch
	// the photo itself (about 4 MB, 0.25 s over USB) and shrink it here.
	body, _, err := c.OpenMedia(ctx, file.Folder, file.Name)
	if err != nil {
		return previewShot{err: err}
	}
	defer body.Close()
	photo, err := io.ReadAll(io.LimitReader(body, maxPreviewBytes+1))
	if err != nil {
		return previewShot{err: err}
	}
	if len(photo) > maxPreviewBytes || !isJPEG(photo) {
		return previewShot{err: errors.New("camera photo is not a usable JPEG")}
	}
	if small, err := shrinkJPEG(photo, previewMaxWidth); err == nil {
		photo = small
	}
	return previewShot{jpeg: photo, file: file}
}

// previewMaxWidth is the width preview photos are shrunk to for the panel.
const previewMaxWidth = 1280

// shrinkJPEG box-averages src down by the smallest integer factor that
// makes it at most maxWidth wide and re-encodes it. Small images are
// returned unchanged. The camera does not turn the pixels when it is
// mounted upside down: it sets the EXIF orientation (3 = turn 180°), which
// the re-encode would drop, so the turn is applied to the pixels here.
func shrinkJPEG(src []byte, maxWidth int) ([]byte, error) {
	img, err := jpeg.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	f := (b.Dx() + maxWidth - 1) / maxWidth
	if f <= 1 {
		return src, nil
	}
	w, h := b.Dx()/f, b.Dy()/f
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if yc, ok := img.(*image.YCbCr); ok {
		// Camera JPEGs decode to YCbCr: average luma over each block and
		// take chroma at its centre, straight from the planes.
		n := f * f
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				px, py := b.Min.X+x*f, b.Min.Y+y*f
				sum := 0
				for dy := 0; dy < f; dy++ {
					row := yc.YOffset(px, py+dy)
					for dx := 0; dx < f; dx++ {
						sum += int(yc.Y[row+dx])
					}
				}
				ci := yc.COffset(px+f/2, py+f/2)
				r, g, bl := color.YCbCrToRGB(uint8(sum/n), yc.Cb[ci], yc.Cr[ci])
				i := dst.PixOffset(x, y)
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = r, g, bl, 0xff
			}
		}
	} else {
		n := uint32(f * f)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				var r, g, bl uint32
				for dy := 0; dy < f; dy++ {
					for dx := 0; dx < f; dx++ {
						cr, cg, cb, _ := img.At(b.Min.X+x*f+dx, b.Min.Y+y*f+dy).RGBA()
						r, g, bl = r+cr, g+cg, bl+cb
					}
				}
				i := dst.PixOffset(x, y)
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8(r/n>>8), uint8(g/n>>8), uint8(bl/n>>8), 0xff
			}
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, orient(dst, exifOrientation(src)), &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Preview returns the latest preview photo.
func (m *Manager) Preview() (Preview, error) {
	if m == nil {
		return Preview{}, ErrNotConfigured
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.preview.JPEG) == 0 {
		return Preview{}, ErrNoPreview
	}
	p := m.preview
	p.JPEG = append([]byte(nil), p.JPEG...)
	return p, nil
}

// exifOrientation reads the EXIF orientation tag (1..8) of a JPEG, or 1
// when there is none or it cannot be read.
func exifOrientation(src []byte) int {
	for i := 2; i+4 <= len(src) && src[i] == 0xFF; {
		marker := src[i+1]
		size := int(src[i+2])<<8 | int(src[i+3])
		if marker == 0xDA || size < 2 || i+2+size > len(src) {
			return 1
		}
		seg := src[i+4 : i+2+size]
		if marker == 0xE1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			return tiffOrientation(seg[6:])
		}
		i += 2 + size
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var u16 func([]byte) uint16
	var u32 func([]byte) uint32
	switch string(t[:2]) {
	case "II":
		u16, u32 = binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	case "MM":
		u16, u32 = binary.BigEndian.Uint16, binary.BigEndian.Uint32
	default:
		return 1
	}
	off := int(u32(t[4:8]))
	if off < 8 || off+2 > len(t) {
		return 1
	}
	n := int(u16(t[off:]))
	for k := 0; k < n; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if u16(t[e:]) == 0x0112 {
			if v := int(u16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// orient turns img upright for EXIF orientation 3 (180°), 6 (90° clockwise)
// and 8 (90° counter-clockwise); mirrored orientations are left as they are.
func orient(img *image.RGBA, o int) *image.RGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	var out *image.RGBA
	var to func(x, y int) (int, int)
	switch o {
	case 3:
		out = image.NewRGBA(image.Rect(0, 0, w, h))
		to = func(x, y int) (int, int) { return w - 1 - x, h - 1 - y }
	case 6:
		out = image.NewRGBA(image.Rect(0, 0, h, w))
		to = func(x, y int) (int, int) { return h - 1 - y, x }
	case 8:
		out = image.NewRGBA(image.Rect(0, 0, h, w))
		to = func(x, y int) (int, int) { return y, w - 1 - x }
	default:
		return img
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			nx, ny := to(x, y)
			copy(out.Pix[out.PixOffset(nx, ny):out.PixOffset(nx, ny)+4], img.Pix[img.PixOffset(x, y):img.PixOffset(x, y)+4])
		}
	}
	return out
}
