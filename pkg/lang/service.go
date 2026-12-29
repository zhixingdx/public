package lang

import (
	"context"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/zhixingdx/public/api/config/v1"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"golang.org/x/text/language"
)

// Service 持有服务自己的消息包。服务嵌入该值，保留各自的领域文案和错误处理方法。
type Service struct {
	Bundle   *i18n.Bundle
	Log      *log.Helper
	defaults map[MsgKey]*i18n.Message
}

// NewService 先装入服务词典，再用当前部署的配置覆盖。默认词典供翻译失败时回退。
func NewService(messages map[language.Tag]map[MsgKey]*i18n.Message, defaults map[MsgKey]*i18n.Message, overrides map[string]*config.Lang, logger log.Logger) Service {
	bundle := i18n.NewBundle(language.English)
	LoadMessage(bundle, messages)
	LoadMessageForConfig(bundle, overrides)
	return Service{
		Bundle:   bundle,
		Log:      log.NewHelper(log.With(logger, "layer", "lang")),
		defaults: defaults,
	}
}

// GetMsg 优先按显式传入的语言匹配，未指定时使用请求协商的语言。
func (s *Service) GetMsg(ctx context.Context, key MsgKey, templateData any, langs ...string) string {
	if len(langs) == 0 {
		langs = GetAcceptArr(ctx)
	}
	msg := s.defaults[key]
	value, err := i18n.NewLocalizer(s.Bundle, langs...).Localize(&i18n.LocalizeConfig{
		MessageID:      key.String(),
		TemplateData:   templateData,
		DefaultMessage: msg,
	})
	if err != nil {
		s.Log.WithContext(ctx).Errorw("fn", "GetMsg", "msg", err)
		return HandleError(key, msg, templateData)
	}
	return value
}
