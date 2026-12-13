package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"github.com/zhixingdx/public/ent/ann"
	"github.com/zhixingdx/public/ent/fieldrule"
)

func stringList(name, comment string, rule fieldrule.StringRule, cfg ann.Field) ent.Field {
	return fieldrule.Items(field.Strings(name).Optional().Default([]string{}).Comment(comment), cfg, rule)
}

func translations(name, comment string, rule fieldrule.StringRule, cfg ann.Field) ent.Field {
	return fieldrule.Values(field.JSON(name, map[string]string{}).Optional().Default(map[string]string{}).Comment(comment), cfg, rule)
}
