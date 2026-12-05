package actioncam

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
)

func TestDeleteMediaRemovesPickedFiles(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "GOPR0001.JPG"}, {Name: "GH010002.MP4"}, {Name: "GOPR0003.JPG"}})
	m := newTestManager(t, cam, Config{})
	n, err := m.DeleteMedia(context.Background(), []MediaRef{{"100GOPRO", "GOPR0001.JPG"}, {"100GOPRO", "GOPR0003.JPG"}})
	if err != nil || n != 2 {
		t.Fatalf("deleted %d, err %v", n, err)
	}
	if got := cam.MediaNames(); !reflect.DeepEqual(got, []string{"GH010002.MP4"}) {
		t.Fatalf("left on card: %v", got)
	}
}

func TestDeleteMediaRefusedWhileRecording(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "GH010002.MP4"}})
	m := newTestManager(t, cam, Config{})
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeVideo}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeleteMedia(context.Background(), []MediaRef{{"100GOPRO", "GH010002.MP4"}}); !errors.Is(err, ErrRecording) {
		t.Fatalf("err = %v", err)
	}
	if len(cam.MediaNames()) != 1 {
		t.Fatal("file deleted while recording")
	}
}

func TestDeleteMediaRejectsOddNames(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	for _, ref := range []MediaRef{{"100GOPRO", "../x.JPG"}, {"..", "GOPR0001.JPG"}, {"100GOPRO", "a&p=b.JPG"}} {
		if _, err := m.DeleteMedia(context.Background(), []MediaRef{ref}); !errors.Is(err, ErrInvalidMediaPath) {
			t.Fatalf("%v: err = %v", ref, err)
		}
	}
	for _, r := range cam.Requests(true) {
		t.Fatalf("camera got a request: %s", r)
	}
}

func TestDeleteMediaUsesGroupDeleteForPhotoGroups(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "G0010009.JPG"}, {Name: "GOPR0001.JPG"}, {Name: "GH010002.MP4"}})
	m := newTestManager(t, cam, Config{})
	if _, err := m.DeleteMedia(context.Background(), []MediaRef{{"100GOPRO", "G0010009.JPG"}, {"100GOPRO", "GOPR0001.JPG"}, {"100GOPRO", "GH010002.MP4"}}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range cam.Requests(true) {
		if strings.Contains(r, "storage/delete") {
			got = append(got, r)
		}
	}
	want := []string{
		"/gp/gpControl/command/storage/delete/group?p=100GOPRO/G0010009.JPG",
		"/gp/gpControl/command/storage/delete?p=100GOPRO/GOPR0001.JPG",
		"/gp/gpControl/command/storage/delete?p=100GOPRO/GH010002.MP4",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("requests: %q", got)
	}
	if len(cam.MediaNames()) != 0 {
		t.Fatalf("left: %v", cam.MediaNames())
	}
}

func TestIsGroupName(t *testing.T) {
	for name, want := range map[string]bool{"G0010009.JPG": true, "G0020037.JPG": true, "GOPR0001.JPG": false, "GH010027.MP4": false, "G001000.JPG": false, "G0010009.MP4": false} {
		if got := isGroupName(name); got != want {
			t.Errorf("%s: %t", name, got)
		}
	}
}
