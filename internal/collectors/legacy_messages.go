package collectors

import "github.com/GeiserX/CashPilot-Desktop/internal/i18n"

// legacyMissingKeyTemplates is go.collectors.keyMustBeConfigured as every locale
// file had it from 4329603f until 1d8ecc9c removed the key (git history). Older
// builds saved it, filled in, as the Earn.fm or Repocket error, in the language the
// app ran in. Before that key existed the message was hardcoded, and was the same
// as the English one.
var legacyMissingKeyTemplates = map[string]string{
	"ar":      "يجب ضبط {var} لجمع أرباح {provider}",
	"de":      "{var} muss konfiguriert sein, um die Einnahmen von {provider} abzurufen",
	"en":      "{var} must be configured to collect {provider} earnings",
	"es":      "Hay que configurar {var} para recoger las ganancias de {provider}",
	"fil":     "Dapat i-configure ang {var} para makolekta ang kita sa {provider}",
	"fr":      "{var} doit être configuré pour collecter les gains {provider}",
	"hi":      "{provider} की कमाई इकट्ठा करने के लिए {var} कॉन्फ़िगर होना चाहिए",
	"id":      "{var} harus diatur untuk mengumpulkan penghasilan {provider}",
	"it":      "{var} deve essere configurato per raccogliere i guadagni di {provider}",
	"ja":      "{provider} の収益を取得するには {var} を設定する必要があります",
	"ko":      "{provider} 수익을 수집하려면 {var}을(를) 구성해야 합니다",
	"nl":      "{var} moet zijn ingesteld om inkomsten van {provider} op te halen",
	"pl":      "Aby zbierać zarobki {provider}, musisz skonfigurować {var}",
	"pt-BR":   "{var} precisa estar configurado para coletar os ganhos do {provider}",
	"ru":      "Чтобы собирать заработок {provider}, нужно настроить {var}",
	"th":      "ต้องตั้งค่า {var} เพื่อเก็บข้อมูลรายได้ {provider}",
	"tr":      "{provider} kazancını toplamak için {var} yapılandırılmalıdır",
	"uk":      "Щоб збирати заробіток {provider}, потрібно налаштувати {var}",
	"vi":      "Phải cấu hình {var} để thu thập thu nhập {provider}",
	"zh-Hans": "必须配置 {var} 才能采集 {provider} 收益",
}

// legacyMissingKey is, per service, the build setting and provider name those old
// messages were filled in with.
var legacyMissingKey = map[string]struct{ setting, provider string }{
	"earnfm":   {"CASHPILOT_EARNFM_SUPABASE_ANON_KEY", "Earn.fm"},
	"repocket": {"CASHPILOT_REPOCKET_FIREBASE_KEY", "Repocket"},
}

// CurrentMessage is the saved error of platform as it reads today. An old
// missing-setting message names a variable the user cannot set; it reads as what
// the collector says now for the same case. Only those exact old texts change: any
// other error, even one that names the same setting, is returned unchanged.
func CurrentMessage(platform, saved string) string {
	legacy, ok := legacyMissingKey[platform]
	if !ok {
		return saved
	}
	args := map[string]any{"var": legacy.setting, "provider": legacy.provider}
	for locale, template := range legacyMissingKeyTemplates {
		if saved == i18n.Format(locale, template, args) {
			return i18n.T("go.collectors.readerUnavailable", "provider", legacy.provider)
		}
	}
	return saved
}
