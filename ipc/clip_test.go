package ipc

import (
	"errors"
	"strings"
	"testing"
)

func TestClipControlRejects(t *testing.T) {
	long := strings.Repeat("a", MaxClipNameBytes+1)
	bad := []*ClipControl{
		{Kind: "clip_unknown", ID: 1},
		{Kind: ClipOffer, ClipKind: ClipText, Items: []ClipItem{{Size: 1}}},                        // no id
		{Kind: ClipOffer, ID: MaxClipID + 1, ClipKind: ClipText, Items: []ClipItem{{Size: 1}}},     // id out of range
		{Kind: ClipOffer, ID: 1, ClipKind: "html", Items: []ClipItem{{Size: 1}}},                   // unknown kind
		{Kind: ClipOffer, ID: 1, ClipKind: ClipText, Items: []ClipItem{{Size: 1}, {Size: 2}}},      // text has one item
		{Kind: ClipOffer, ID: 1, ClipKind: ClipText, Items: []ClipItem{{Size: 0}}},                 // empty text
		{Kind: ClipOffer, ID: 1, ClipKind: ClipText, Items: []ClipItem{{Size: 1, Name: "a"}}},      // text has no name
		{Kind: ClipOffer, ID: 1, ClipKind: ClipFile, Items: []ClipItem{{Size: 1}}},                 // file needs a name
		{Kind: ClipOffer, ID: 1, ClipKind: ClipFile, Items: []ClipItem{{Size: 1, Name: "a\nb"}}},   // control character
		{Kind: ClipOffer, ID: 1, ClipKind: ClipFile, Items: []ClipItem{{Size: 1, Name: long}}},     // too long
		{Kind: ClipOffer, ID: 1, ClipKind: ClipFile, Items: []ClipItem{{Size: -1, Name: "a"}}},     // negative size
		{Kind: ClipOffer, ID: 1, ClipKind: ClipFile, Items: make([]ClipItem, MaxClipItems+1)},      // too many
		{Kind: ClipOffer, ID: 1, ClipKind: ClipText, Items: []ClipItem{{Size: 1}}, Reason: "busy"}, // unrelated field
		{Kind: ClipAccept, ID: 1, ClipKind: ClipText},                                              // unrelated field
		{Kind: ClipReject, ID: 1, Reason: "because"},                                               // unknown reason
		{Kind: ClipAbort, ID: 1, Reason: "busy"},                                                   // not an abort reason
		{Kind: ClipAvailable, ID: 1},                                                               // no id in announcements
		{Kind: ClipAvailable, Items: []ClipItem{{Size: 1}}},                                        // items without a kind
		{Kind: ClipFetch, ID: 1},                     // no kind
		{Kind: ClipDone, ID: 1, Names: []string{""}}, // empty name
		{Kind: ClipPolicyKind},                       // no policy
		{Kind: ClipPolicyKind, Policy: &ClipPolicy{ToHost: []string{"text"}, MaxText: 1, MaxImage: 1, MaxFile: 1, MaxFiles: 1, MaxTotal: 1, Rate: MinClipRate}}, // to_client missing
	}
	for i, c := range bad {
		if err := c.Validate(); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%d (%s): accepted", i, c.Kind)
		}
	}
	p := testPolicy()
	p.Rate = MaxClipRate + 1
	if p.Validate() == nil {
		t.Error("rate above the maximum accepted")
	}
	p = testPolicy()
	p.ToHost = []string{ClipText, ClipText}
	if p.Validate() == nil {
		t.Error("duplicate kind accepted")
	}
}

func TestClipPolicyChecks(t *testing.T) {
	p := testPolicy()
	p.ToClient = []string{ClipText}
	if !p.Allows(true, ClipFile) || p.Allows(false, ClipFile) || !p.Allows(false, ClipText) {
		t.Error("Allows")
	}
	if r := p.CheckItems(ClipText, []ClipItem{{Size: 1 << 20}}); r != "" {
		t.Errorf("text at the limit: %q", r)
	}
	if r := p.CheckItems(ClipText, []ClipItem{{Size: 1<<20 + 1}}); r != "too_large" {
		t.Errorf("text over the limit: %q", r)
	}
	many := make([]ClipItem, 21)
	if r := p.CheckItems(ClipFile, many); r != "too_large" {
		t.Errorf("too many files: %q", r)
	}
	p.MaxTotal = 10
	if r := p.CheckItems(ClipFile, []ClipItem{{Size: 6, Name: "a"}, {Size: 6, Name: "b"}}); r != "too_large" {
		t.Errorf("total over the limit: %q", r)
	}
}

func TestClipChunk(t *testing.T) {
	d := &ClipData{ID: 3, Item: 2, Offset: 1 << 33, Data: []byte{1, 2, 3}}
	b := AppendClipChunk(nil, d)
	if len(b) != clipDataHeaderSize+3 {
		t.Fatalf("length %d", len(b))
	}
	got, err := ParseClipChunk(b)
	if err != nil || got.ID != 3 || got.Item != 2 || got.Offset != 1<<33 || string(got.Data) != "\x01\x02\x03" {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	b[clipDataHeaderSize] = 9 // the parsed data is a copy
	if got.Data[0] != 1 {
		t.Error("data not copied")
	}
	for _, bad := range [][]byte{
		nil,
		make([]byte, clipDataHeaderSize), // no data
		AppendClipChunk(nil, &ClipData{ID: 0, Data: []byte{1}}), // id 0
		AppendClipChunk(nil, &ClipData{ID: 1, Item: MaxClipItems, Data: []byte{1}}),
		AppendClipChunk(nil, &ClipData{ID: 1, Data: make([]byte, MaxClipChunk+1)}),
	} {
		if _, err := ParseClipChunk(bad); err == nil {
			t.Errorf("accepted %d bytes", len(bad))
		}
	}
}

func TestClipDirections(t *testing.T) {
	cases := []struct {
		role string
		m    Message
		ok   bool
	}{
		{RoleGateway, &ClipControl{Kind: ClipPolicyKind, Policy: testPolicy()}, true},
		{RoleHelper, &ClipControl{Kind: ClipPolicyKind, Policy: testPolicy()}, false},
		{RoleGateway, &ClipControl{Kind: ClipAvailable}, false},
		{RoleHelper, &ClipControl{Kind: ClipAvailable}, true},
		{RoleHelper, &ClipControl{Kind: ClipFetch, ID: 1, ClipKind: ClipText}, false},
		{RoleGateway, &ClipControl{Kind: ClipFetch, ID: 1, ClipKind: ClipText}, true},
		{RoleHelper, &ClipData{ID: 1, Data: []byte{1}}, true},
		{RoleGateway, &ClipData{ID: 1, Data: []byte{1}}, true},
		{RoleHelper, &Control{Kind: CtrlInputScene, Scene: SceneLocked}, true},
		{RoleGateway, &Control{Kind: CtrlInputScene, Scene: SceneLocked}, false},
		{RoleGateway, &Control{Kind: CtrlHostLayout, Layout: LayoutUS}, true},
		{RoleHelper, &Control{Kind: CtrlHostLayout, Layout: LayoutUS}, false},
		{RoleGateway, &Control{Kind: CtrlInputCountsRequest}, true},
		{RoleHelper, &Control{Kind: CtrlInputCounts, Counts: &InputCounts{}}, true},
		{RoleGateway, &Control{Kind: CtrlInputCounts, Counts: &InputCounts{}}, false},
		{RoleHelper, &Control{Kind: CtrlDesktop, Active: new(bool)}, true},
		{RoleGateway, &Control{Kind: CtrlDesktop, Active: new(bool)}, false},
		{RoleHelper, &Control{Kind: CtrlInputBlocked, Active: new(bool)}, true},
		{RoleGateway, &Control{Kind: CtrlInputBlocked, Active: new(bool)}, false},
		{RoleHelper, &Control{Kind: CtrlElevatedFront, Active: new(true)}, true},
		{RoleGateway, &Control{Kind: CtrlElevatedFront, Active: new(true)}, false},
		{RoleHelper, &Control{Kind: CtrlCaptureClosed, Reason: CaptureClosedExternal}, true},
		{RoleGateway, &Control{Kind: CtrlCaptureClosed, Reason: CaptureClosedExternal}, false},
		{RoleHelper, &Control{Kind: CtrlNoPicture, Reason: NoPictureFailed}, true},
		{RoleGateway, &Control{Kind: CtrlNoPicture, Reason: NoPictureFailed}, false},
		{RoleHelper, &Control{Kind: CtrlNoLock, Reason: NoLockUnclear}, true},
		{RoleGateway, &Control{Kind: CtrlNoLock, Reason: NoLockUnclear}, false},
		{RoleHelper, &Control{Kind: CtrlTextUndelivered}, true},
		{RoleGateway, &Control{Kind: CtrlTextUndelivered}, false},
		{RoleGateway, &Control{Kind: CtrlKeySource, Source: KeySourceKeyField}, true},
		{RoleHelper, &Control{Kind: CtrlKeySource, Source: KeySourceKeyField}, false},
		{RoleHelper, &AudioFrame{Data: []byte{1}}, true},
		{RoleGateway, &AudioFrame{Data: []byte{1}}, false},
		{RoleGateway, &Control{Kind: CtrlSetSound, Active: new(bool)}, true},
		{RoleHelper, &Control{Kind: CtrlSetSound, Active: new(bool)}, false},
		{RoleGateway, &Control{Kind: CtrlSetScreen, Width: 640, Height: 984}, true},
		{RoleHelper, &Control{Kind: CtrlSetScreen, Width: 640, Height: 984}, false},
		{RoleHelper, &Control{Kind: CtrlSoundState, Active: new(bool)}, true},
		{RoleGateway, &Control{Kind: CtrlSoundState, Active: new(bool)}, false},
		{RoleGateway, &Control{Kind: CtrlWatchField, Active: new(bool)}, true},
		{RoleHelper, &Control{Kind: CtrlWatchField, Active: new(bool)}, false},
		{RoleHelper, &Control{Kind: CtrlTextField, Active: new(bool)}, true},
		{RoleGateway, &Control{Kind: CtrlTextField, Active: new(bool)}, false},
	}
	for _, c := range cases {
		if err := allowed(c.role, c.m); (err == nil) != c.ok {
			t.Errorf("%s sending %T: err=%v, want ok=%v", c.role, c.m, err, c.ok)
		}
	}
}

func TestSecureInputControls(t *testing.T) {
	bad := []*Control{
		{Kind: CtrlInputScene},                                       // no scene
		{Kind: CtrlInputScene, Scene: "screensaver"},                 // unknown scene
		{Kind: CtrlHostLayout, Layout: "de"},                         // unknown layout
		{Kind: CtrlInputCounts},                                      // no counts
		{Kind: CtrlInputCountsRequest, Counts: &InputCounts{}},       // counts only in input_counts
		{Kind: CtrlSecureInputRefused, Text: "x"},                    // no content, ever
		{Kind: CtrlReleaseAll, Scene: SceneNormal},                   // scene only in input_scene
		{Kind: CtrlInputScene, Scene: SceneLocked, Layout: LayoutUS}, // extra field
		{Kind: CtrlInputBlocked},                                     // no active
		{Kind: CtrlInputBlocked, Active: new(true), Text: "x"},       // never names the window or the program
		{Kind: CtrlElevatedFront},                                    // no active
		{Kind: CtrlElevatedFront, Active: new(true), Text: "x"},      // never names the window or the program
		{Kind: CtrlReleaseAll, Active: new(true)},                    // active only in desktop, input_blocked and elevated_front
		{Kind: CtrlNoPicture},                                        // no reason
		{Kind: CtrlNoPicture, Reason: CaptureClosedExternal},         // a reason of another kind
		{Kind: CtrlCaptureClosed, Reason: NoPictureFailed},           // the same, the other way round
		{Kind: CtrlNoPicture, Reason: NoPictureFailed, Text: "x"},    // never the error text
		{Kind: CtrlNoLock},                                           // no reason
		{Kind: CtrlNoLock, Reason: CaptureClosedExternal},            // a reason of another kind
		{Kind: CtrlTextUndelivered, Text: "x"},                       // never the dropped text
		{Kind: CtrlTextUndelivered, Active: new(true)},               // no fields
	}
	for i, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%d (%s): accepted", i, c.Kind)
		}
	}
}
