package secret

import (
	"context"
	"math/bits"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
)

// ValidateNewPassword 在新设凭据时检查字符个数、字符类别和可用于登录的账号标识。
func ValidateNewPassword(ctx context.Context, messages *lang.CommonLang, password string, accounts ...string) error {
	if utf8.RuneCountInString(password) < 8 {
		return fault.ErrorBadRequest("%s", messages.GetPasswordTooShortMsg(ctx))
	}
	var classes uint8
	for _, r := range password {
		switch {
		case unicode.IsLower(r):
			classes |= 1
		case unicode.IsUpper(r):
			classes |= 2
		case unicode.IsDigit(r):
			classes |= 4
		case r == ' ' || (r >= '!' && r <= '~' && !unicode.IsLetter(r) && !unicode.IsDigit(r)):
			classes |= 8
		}
	}
	if bits.OnesCount8(classes) < 2 {
		return fault.ErrorBadRequest("%s", messages.GetPasswordClassesMsg(ctx))
	}
	for _, account := range accounts {
		if account != "" && strings.EqualFold(password, account) {
			return fault.ErrorBadRequest("%s", messages.GetPasswordMatchesAccountMsg(ctx))
		}
	}
	return nil
}
