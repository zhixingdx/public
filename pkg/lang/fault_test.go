package lang_test

import (
	"context"
	"testing"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"golang.org/x/text/language"
)

func TestFaultCatalogDefinesAndLocalizesAcrossLanguages(t *testing.T) {
	en := map[lang.MsgKey]*i18n.Message{}
	zh := map[lang.MsgKey]*i18n.Message{}
	hant := map[lang.MsgKey]*i18n.Message{}
	ru := map[lang.MsgKey]*i18n.Message{}

	catalog := lang.FaultCatalog{En: en, Zh: zh, ZhHant: hant, Ru: ru}
	quotaFault := catalog.Define(
		"quotaExceeded",
		fault.ErrorConflict,
		"Quota {{.Limit}} exceeded",
		"已超出配额上限 {{.Limit}}",
		"已超出配額上限 {{.Limit}}",
		"Превышен лимит {{.Limit}}",
	)

	bundle := i18n.NewBundle(language.English)
	lang.LoadMessage(bundle, map[language.Tag]map[lang.MsgKey]*i18n.Message{
		language.English:            en,
		language.SimplifiedChinese:  zh,
		language.TraditionalChinese: hant,
		language.Russian:            ru,
	})
	commonLang := lang.NewCommonLang(nil, log.DefaultLogger)

	localized := lang.LocalizeOrSanitizeError(
		context.Background(),
		quotaFault.With(map[string]any{"Limit": 10}),
		commonLang,
		func(_ context.Context, key lang.MsgKey, params map[string]any) string {
			loc := i18n.NewLocalizer(bundle, "zh-CN")
			msg, err := loc.Localize(&i18n.LocalizeConfig{
				MessageID:    key.String(),
				TemplateData: params,
			})
			require.NoError(t, err)
			return msg
		},
	)
	se := kerrors.FromError(localized)
	require.Equal(t, int32(409), se.Code)
	require.Equal(t, "已超出配额上限 10", se.Message)
}
