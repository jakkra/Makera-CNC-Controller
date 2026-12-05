package actioncam

import "testing"

func TestParseStatusReportsUpsideDown(t *testing.T) {
	for _, tc := range []struct {
		orientation string
		want        bool
	}{{"0", false}, {"1", true}, {"2", false}} {
		st, err := parseStatus([]byte(`{"status":{"89":13,"86":` + tc.orientation + `},"settings":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		if st.UpsideDown != tc.want {
			t.Fatalf("orientation %s: upside down = %v", tc.orientation, st.UpsideDown)
		}
	}
}
