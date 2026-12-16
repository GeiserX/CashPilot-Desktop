package collectors

import (
	"context"
	"strings"
	"testing"
)

// A person who presses Collect sees the error as written here. "Collector for
// proxybase-xyz is not ported yet" and "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be
// configured" are words for the developer: they name an internal slug or an
// environment variable the person cannot set in the app. The message must say what
// CashPilotClub cannot do and what to do instead.
func TestCollectorMessagesSayWhatAPersonCanDo(t *testing.T) {
	t.Setenv("CASHPILOT_EARNFM_SUPABASE_ANON_KEY", "")
	t.Setenv("CASHPILOT_REPOCKET_FIREBASE_KEY", "")
	registry := newTestRegistry(t, &stubTransport{})
	cases := []struct {
		slug, provider string
		creds          map[string]string
	}{
		{"proxybase-xyz", "", nil},
		{"earnfm", "Earn.fm", map[string]string{"EARNFM_EMAIL": "a@example.com", "EARNFM_PASSWORD": "x"}},
		{"repocket", "Repocket", map[string]string{"REPOCKET_EMAIL": "a@example.com", "REPOCKET_PASSWORD": "x"}},
	}
	for _, c := range cases {
		record, err := registry.Collect(context.Background(), c.slug, c.creds)
		if err != nil {
			t.Fatalf("%s: %v", c.slug, err)
		}
		msg := record.Error
		for _, dev := range []string{"ported", "Collector for", "CASHPILOT_", "must be configured", c.slug + " "} {
			if strings.Contains(msg, dev) {
				t.Errorf("%s: %q holds developer words %q", c.slug, msg, dev)
			}
		}
		if !strings.Contains(msg, "website or app") {
			t.Errorf("%s: %q does not say where to check the balance instead", c.slug, msg)
		}
		if c.provider != "" && !strings.Contains(msg, c.provider) {
			t.Errorf("%s: %q does not name %s", c.slug, msg, c.provider)
		}
	}
}

// Older builds saved the missing-setting message in the language the app ran in
// (go.collectors.keyMustBeConfigured, as every locale file had it before it was
// removed). None of them may be left naming a variable the person cannot set.
func TestEveryLanguagesOldMissingKeyTextIsRewritten(t *testing.T) {
	cases := []struct{ locale, platform, saved string }{
		{"ar", "earnfm", "يجب ضبط CASHPILOT_EARNFM_SUPABASE_ANON_KEY لجمع أرباح Earn.fm"},
		{"ar", "repocket", "يجب ضبط CASHPILOT_REPOCKET_FIREBASE_KEY لجمع أرباح Repocket"},
		{"de", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY muss konfiguriert sein, um die Einnahmen von Earn.fm abzurufen"},
		{"de", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY muss konfiguriert sein, um die Einnahmen von Repocket abzurufen"},
		{"en", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be configured to collect Earn.fm earnings"},
		{"en", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY must be configured to collect Repocket earnings"},
		{"es", "earnfm", "Hay que configurar CASHPILOT_EARNFM_SUPABASE_ANON_KEY para recoger las ganancias de Earn.fm"},
		{"es", "repocket", "Hay que configurar CASHPILOT_REPOCKET_FIREBASE_KEY para recoger las ganancias de Repocket"},
		{"fil", "earnfm", "Dapat i-configure ang CASHPILOT_EARNFM_SUPABASE_ANON_KEY para makolekta ang kita sa Earn.fm"},
		{"fil", "repocket", "Dapat i-configure ang CASHPILOT_REPOCKET_FIREBASE_KEY para makolekta ang kita sa Repocket"},
		{"fr", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY doit être configuré pour collecter les gains Earn.fm"},
		{"fr", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY doit être configuré pour collecter les gains Repocket"},
		{"hi", "earnfm", "Earn.fm की कमाई इकट्ठा करने के लिए CASHPILOT_EARNFM_SUPABASE_ANON_KEY कॉन्फ़िगर होना चाहिए"},
		{"hi", "repocket", "Repocket की कमाई इकट्ठा करने के लिए CASHPILOT_REPOCKET_FIREBASE_KEY कॉन्फ़िगर होना चाहिए"},
		{"id", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY harus diatur untuk mengumpulkan penghasilan Earn.fm"},
		{"id", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY harus diatur untuk mengumpulkan penghasilan Repocket"},
		{"it", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY deve essere configurato per raccogliere i guadagni di Earn.fm"},
		{"it", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY deve essere configurato per raccogliere i guadagni di Repocket"},
		{"ja", "earnfm", "Earn.fm の収益を取得するには CASHPILOT_EARNFM_SUPABASE_ANON_KEY を設定する必要があります"},
		{"ja", "repocket", "Repocket の収益を取得するには CASHPILOT_REPOCKET_FIREBASE_KEY を設定する必要があります"},
		{"ko", "earnfm", "Earn.fm 수익을 수집하려면 CASHPILOT_EARNFM_SUPABASE_ANON_KEY을(를) 구성해야 합니다"},
		{"ko", "repocket", "Repocket 수익을 수집하려면 CASHPILOT_REPOCKET_FIREBASE_KEY을(를) 구성해야 합니다"},
		{"nl", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY moet zijn ingesteld om inkomsten van Earn.fm op te halen"},
		{"nl", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY moet zijn ingesteld om inkomsten van Repocket op te halen"},
		{"pl", "earnfm", "Aby zbierać zarobki Earn.fm, musisz skonfigurować CASHPILOT_EARNFM_SUPABASE_ANON_KEY"},
		{"pl", "repocket", "Aby zbierać zarobki Repocket, musisz skonfigurować CASHPILOT_REPOCKET_FIREBASE_KEY"},
		{"pt-BR", "earnfm", "CASHPILOT_EARNFM_SUPABASE_ANON_KEY precisa estar configurado para coletar os ganhos do Earn.fm"},
		{"pt-BR", "repocket", "CASHPILOT_REPOCKET_FIREBASE_KEY precisa estar configurado para coletar os ganhos do Repocket"},
		{"ru", "earnfm", "Чтобы собирать заработок Earn.fm, нужно настроить CASHPILOT_EARNFM_SUPABASE_ANON_KEY"},
		{"ru", "repocket", "Чтобы собирать заработок Repocket, нужно настроить CASHPILOT_REPOCKET_FIREBASE_KEY"},
		{"th", "earnfm", "ต้องตั้งค่า CASHPILOT_EARNFM_SUPABASE_ANON_KEY เพื่อเก็บข้อมูลรายได้ Earn.fm"},
		{"th", "repocket", "ต้องตั้งค่า CASHPILOT_REPOCKET_FIREBASE_KEY เพื่อเก็บข้อมูลรายได้ Repocket"},
		{"tr", "earnfm", "Earn.fm kazancını toplamak için CASHPILOT_EARNFM_SUPABASE_ANON_KEY yapılandırılmalıdır"},
		{"tr", "repocket", "Repocket kazancını toplamak için CASHPILOT_REPOCKET_FIREBASE_KEY yapılandırılmalıdır"},
		{"uk", "earnfm", "Щоб збирати заробіток Earn.fm, потрібно налаштувати CASHPILOT_EARNFM_SUPABASE_ANON_KEY"},
		{"uk", "repocket", "Щоб збирати заробіток Repocket, потрібно налаштувати CASHPILOT_REPOCKET_FIREBASE_KEY"},
		{"vi", "earnfm", "Phải cấu hình CASHPILOT_EARNFM_SUPABASE_ANON_KEY để thu thập thu nhập Earn.fm"},
		{"vi", "repocket", "Phải cấu hình CASHPILOT_REPOCKET_FIREBASE_KEY để thu thập thu nhập Repocket"},
		{"zh-Hans", "earnfm", "必须配置 CASHPILOT_EARNFM_SUPABASE_ANON_KEY 才能采集 Earn.fm 收益"},
		{"zh-Hans", "repocket", "必须配置 CASHPILOT_REPOCKET_FIREBASE_KEY 才能采集 Repocket 收益"},
	}
	for _, c := range cases {
		if got := CurrentMessage(c.platform, c.saved); got == c.saved || strings.Contains(got, "CASHPILOT_") {
			t.Errorf("%s %s: %q was not rewritten (got %q)", c.locale, c.platform, c.saved, got)
		}
	}
}
