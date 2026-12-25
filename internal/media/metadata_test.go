package media

import "testing"

func TestProbeMetadata(t *testing.T) {
	for _, tc := range []struct {
		json     string
		duration float64
		codec    string
		bad      bool
	}{
		{`{"streams":[{"codec_name":"hevc","height":2160}],"format":{"duration":"42.5"}}`, 42.5, "h265", false},
		{`{"streams":[{"codec_name":"h264","height":1080,"duration":"2.75"}],"format":{"duration":"N/A"}}`, 2.75, "h264", false},
		{`{"streams":[{"codec_name":"h264","height":1080}],"format":{"duration":"NaN"}}`, 0, "", true},
		{`{"streams":[]}`, 0, "", true},
	} {
		m, err := parseMetadata([]byte(tc.json))
		if (err != nil) != tc.bad {
			t.Fatalf("unexpected error: %v", err)
		}
		if !tc.bad && (m.Duration != tc.duration || m.Codec != tc.codec) {
			t.Fatalf("unexpected metadata: %+v", m)
		}
	}

	mp4Dome := `{"streams":[{"codec_name":"hevc","width":7680,"height":3840,"sample_aspect_ratio":"1:1","side_data_list":[{"side_data_type":"Stereo 3D","type":"side by side"},{"side_data_type":"Spherical Mapping","projection":"equirectangular","bound_left":1073741824,"bound_right":1073741824}]}],"format":{"duration":"10"}}`
	m, err := parseMetadata([]byte(mp4Dome))
	if err != nil || m.MetaStereoMode != "sbs" || m.MetaScreenType != "dome" || m.SAR != 1.0 {
		t.Fatalf("unexpected mp4 spherical dome metadata: %+v err=%v", m, err)
	}

	mp4Sphere := `{"streams":[{"codec_name":"hevc","width":3840,"height":1920,"side_data_list":[{"side_data_type":"Spherical Mapping","projection":"equirectangular","bound_left":0,"bound_right":0}]}],"format":{"duration":"10"}}`
	m, err = parseMetadata([]byte(mp4Sphere))
	if err != nil || m.MetaScreenType != "sphere" {
		t.Fatalf("unexpected mp4 spherical sphere metadata: %+v err=%v", m, err)
	}

	mkvTB := `{"streams":[{"codec_name":"h264","width":1920,"height":2160,"tags":{"stereo_mode":"top_bottom"}}],"format":{"duration":"10"}}`
	m, err = parseMetadata([]byte(mkvTB))
	if err != nil || m.MetaStereoMode != "tb" {
		t.Fatalf("unexpected mkv stereo tag metadata: %+v err=%v", m, err)
	}
}
