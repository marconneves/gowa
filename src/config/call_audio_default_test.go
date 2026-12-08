package config

import "testing"

// Live calls hook whatsmeow internals and carry a ban risk: they must stay opt-in,
// including in the published image (which sets no WHATSAPP_CALL_AUDIO).
func TestLiveCallsAreOffByDefault(t *testing.T) {
	if WhatsappCallAudio {
		t.Fatal("WhatsappCallAudio must default to false")
	}
	if WhatsappCallAudioICEPort != 0 || len(WhatsappCallAudioICEIPs) != 0 {
		t.Fatal("call ICE settings must default to empty")
	}
}
