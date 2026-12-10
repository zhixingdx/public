package mixin

import (
	"strings"
	"testing"

	"entgo.io/ent"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/pkg/utils"
)

func TestStringCollectionBoundaries(t *testing.T) {
	for _, m := range []ent.Mixin{TitleI18n{}, SubTitleI18n{}, TitlePublicReadableI18n{}, SubTitlePublicReadableI18n{}, CoverI18n{}} {
		d := m.Fields()[0].Descriptor()
		check := d.Validators[0].(func(map[string]string) error)
		s := strings.Repeat("😀", 511)
		if d.Name == "coverI18n" {
			s += "abc"
		}
		require.NoError(t, check(map[string]string{"en": "", "zh": s}))
		require.Error(t, check(map[string]string{"en": "", "zh": s + "a"}))
	}
	for _, tc := range []struct {
		field ent.Field
		limit string
	}{
		{TagIDs{}.Fields()[0], strings.Repeat("😀", 63)},
		{TagIDs{Mode: TagModeID}.Fields()[0], strings.Repeat("a", 15)},
		{HiddenLanguages{}.Fields()[0], strings.Repeat("a", 15)},
		{PlatformVisibilityScope{}.Fields()[1], strings.Repeat("a", 63)},
	} {
		check := tc.field.Descriptor().Validators[0].(func([]string) error)
		require.NoError(t, check(nil))
		require.NoError(t, check([]string{tc.limit}))
		require.Error(t, check([]string{tc.limit, tc.limit + "a"}))
	}
	require.Error(t, TenantVisibilityScope{}.Fields()[1].Descriptor().Validators[0].(func([]string) error)([]string{" a"}))
}

func TestMaskedMailFitsColumn(t *testing.T) {
	raw := "a@b." + strings.Repeat("c", 59)
	require.Len(t, raw, 63)
	require.NoError(t, Mail{}.Fields()[0].Descriptor().Validators[0].(func(string) error)(utils.MaskMail(raw)))
}
