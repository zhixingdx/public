package secret

import (
	"context"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"testing"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

func TestNewPasswordRequirements(t *testing.T) {
	messages := lang.NewCommonLang(nil, log.DefaultLogger)
	for _, tc := range []struct{ password, account, locale, want string }{
		{"ééééé1", "", "zh", "口令至少需要 8 个字符。"},
		{"abcdefgh", "", "en", "Use at least two of lowercase letters, uppercase letters, digits and special characters."},
		{"name@demo.test", "name@demo.test", "ru", "Пароль не должен совпадать с именем входа."},
		{"HelloXYZ", "", "en", ""}, {"short 12", "", "en", ""}, {"1234567!", "", "en", ""}, {"安全测试乙丙A1", "", "zh", ""},
	} {
		ctx := meta.SetValue(context.Background(), "language", tc.locale)
		err := ValidateNewPassword(ctx, messages, tc.password, tc.account)
		if tc.want == "" {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		if !fault.IsBadRequest(err) || kerrors.FromError(err).Message != tc.want {
			t.Fatalf("%s: %v", tc.locale, err)
		}
	}
}
