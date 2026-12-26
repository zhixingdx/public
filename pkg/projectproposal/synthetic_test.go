package projectproposal

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestProjectContracts(t *testing.T) {
	for _, tc := range []struct {
		action, contract string
		member           bool
	}{
		{"draftProgress", "project-progress-v2", false},
		{"askProject", "project-qa-v1", true},
	} {
		if Contract(tc.action) != tc.contract || Action(tc.contract) != tc.action ||
			Operation(tc.contract) != "shared-project/"+tc.action+"/v1" ||
			!Supports(tc.contract, "staff") || Supports(tc.contract, "member") != tc.member ||
			Supports(tc.contract, "service") || Supports(tc.contract, "") {
			t.Fatalf("用途和受众不匹配 %s", tc.contract)
		}
	}
	for _, other := range []string{"", "previewPlan", "project-progress-v1", "project-qa-v2", "askproject"} {
		if Action(other) != "" || Contract(other) != "" || Operation(other) != "" || Supports(other, "staff") {
			t.Errorf("未登记用途 %q", other)
		}
	}
	if TemplateDigest("previewPlan") != "0a9d96f3f8b3098a4278e1ebd57ffd40e74eef4294ec2f843ab73bbb8f528a3f" {
		t.Fatal("进展和问答的模板调整不应改变计划拆解")
	}
}

func TestSyntheticCanonical(t *testing.T) {
	in := Input{Goal: "确定交付情况", Facts: []Fact{{ID: "a", Kind: "task", Content: "设备到场，验收仍需排期"}, {ID: "b", Kind: "record", Content: "已确认"}}}
	raw, ok := Synthetic(ProgressContract, in)
	if !ok {
		t.Fatal("应允许不填附言")
	}
	if got, ok := ParseSynthetic(ProgressContract, raw); !ok || !reflect.DeepEqual(in, got) {
		t.Fatal("规范题面无法还原")
	}
	for _, invalid := range []string{" " + raw, raw + "{}", strings.Replace(raw, "Goal", "goal", 1), `{"Expected":"a",` + raw[1:], `{"Goal":"leak",` + raw[1:], strings.Repeat("x", 65537)} {
		if _, ok := ParseSynthetic(ProgressContract, invalid); ok {
			t.Fatal("允许了非规范编码或隐藏字段")
		}
	}
	for _, contract := range []string{QAContract, "project-progress-v1", "previewPlan", ""} {
		if _, ok := ParseSynthetic(contract, raw); ok {
			t.Fatalf("无问题题面不适用于 %q", contract)
		}
	}
	for _, question := range []string{"", " \t\n　", "\xff", "坏\ufffd字", strings.Repeat("长", 2667)} {
		in.Question = question
		if _, ok := Synthetic(QAContract, in); ok {
			t.Fatal("空白、编码异常或超限问题不应送模")
		}
	}
	in.Question = ""
	in.Goal = strings.Repeat("a", 7990)
	in.Facts[0].Content = strings.Repeat("b", 59000)
	if _, ok := Prompt(ProgressContract, in); ok {
		t.Fatal("完整消息超限")
	}
}

func TestSyntheticAndFormalPrompt(t *testing.T) {
	in := Input{Goal: "交付", Criteria: "客户签收", Facts: []Fact{
		{ID: "T2", Kind: "task", Content: "客户签收待排期", DueAt: 9007199254740993},
		{ID: "R1", Kind: "record", Content: "开发联调完成"},
	}}
	for contract, question := range map[string]string{
		ProgressContract: " 请用两句话\n不要把「已联调」写成「已验收」。 ",
		QAContract:       "截至北京时间 12 月 6 日 18 时，谁已签收？\n核对 <T2> 与 \"R1\"。",
	} {
		in.Question = question
		raw, ok := Synthetic(contract, in)
		got, parsed := ParseSynthetic(contract, raw)
		if !ok || !parsed || !reflect.DeepEqual(in, got) {
			t.Fatalf("问题、附言或事实未原样还原 %s", contract)
		}
		formal, ok := Render(Action(contract), in)
		if !ok || !slices.Equal(formal.DocumentIDs, []string{"T2", "R1"}) {
			t.Fatalf("正式材料顺序不符 %s", contract)
		}
		text, ok := Prompt(contract, got)
		quoted, _ := json.Marshal(question)
		if !ok || text != formal.Prompt+"\n\n[资料片段]\n"+strings.Join(formal.Passages, "\n\n[资料片段]\n") ||
			!strings.Contains(text, `"question":`+string(quoted)) || strings.Count(text, "[资料片段]") != 2 ||
			strings.Index(text, "客户签收待排期") >= strings.Index(text, "开发联调完成") {
			t.Fatalf("正式与试跑用户消息不一致 %s", contract)
		}
		got.Question += "？"
		changed, ok := Synthetic(contract, got)
		message, valid := Prompt(contract, got)
		if !ok || !valid || changed == raw || message == text {
			t.Fatalf("问题变更未进入原题与送模消息 %s", contract)
		}
	}
}

func TestSyntheticAndOutputByteLimits(t *testing.T) {
	for _, contract := range []string{ProgressContract, QAContract} {
		in := Input{Question: strings.Repeat("问", 2666) + "ab", Facts: []Fact{{ID: "A", Kind: "record"}}}
		prefix, ok := Prompt(contract, in)
		if !ok {
			t.Fatal("应允许 8000 字节问题")
		}
		in.Facts[0].Content = strings.Repeat("a", MaxMessageBytes-len(prefix))
		if p, ok := Prompt(contract, in); !ok || len(p) != MaxMessageBytes {
			t.Fatal("应允许完整消息刚好到达上限")
		}
		in.Facts[0].Content += "a"
		if _, ok := Synthetic(contract, in); ok {
			t.Fatal("不能为保留题自动截断选材")
		}
		answer := func(text string) string { return `{"text":"` + text + `","sources":["A"]}` }
		body := strings.Repeat("文", 5333) + "!"
		raw := answer(body)
		raw += strings.Repeat(" ", MaxOutputBytes-len(raw))
		if p, ok := Parse(raw, Action(contract), in.SourceIDs()); !ok || p.Text != body {
			t.Fatal("应允许原始输出和正文恰好到达字节上限")
		}
		for _, bad := range []string{raw + " ", answer(body + "!"), `{"text":"缺证","sources":[]}`, `{"text":"完成","sources":["a"]}`, `{"text":"完成","sources":["A"],"disposition":"answer"}`} {
			if _, ok := Parse(bad, Action(contract), in.SourceIDs()); ok {
				t.Fatal("拒绝超限、无引用、错误引用和未授权输出字段")
			}
		}
	}
}

func TestProjectFamilyAndSources(t *testing.T) {
	in := Input{Goal: "汇总进展", Facts: []Fact{{ID: "T1", Kind: "task", Content: "联调  完成"}, {ID: "R1", Kind: "record", Content: "尚未验收"}}}
	family := FamilyDigest("unit", in)
	if len(family) != 64 || FamilyDigest("else", in) == family || FamilyDigest("", in) != "" || FamilyDigest("unit", Input{}) != "" {
		t.Fatal("题族必须按单位隔离且需有效事实")
	}
	if !ValidSources(in, []string{"R1"}, []string{"T1"}) || ValidSources(in, []string{"T1"}, []string{"T1"}) ||
		ValidSources(in, []string{"R1", "R1"}) || ValidSources(in, []string{"other"}) {
		t.Fatal("引用越界或必引禁引冲突")
	}
	in.Goal, in.Criteria, in.Question = "新目标", "新标准", "现在是否已验收？"
	in.Facts[0].ID, in.Facts[0].Content = "U2", "\n联调\t完成　"
	slices.Reverse(in.Facts)
	copy := in.Facts[0]
	copy.ID = "duplicate"
	in.Facts = append(in.Facts, copy)
	if FamilyDigest("unit", in) != family {
		t.Fatal("换用途、空白、编号、顺序或重复相同材料不能制造独立题族")
	}
	in.Facts[1].Status = "closed"
	if FamilyDigest("unit", in) == family {
		t.Fatal("变更状态应改变材料摘要")
	}
	in.Facts[1].ID = "R1"
	if in.SourceIDs() != nil || ValidSources(in, []string{"R1"}) || FamilyDigest("unit", in) != "" {
		t.Fatal("不能接收冲突来源")
	}
}

func TestProjectFamilyIgnoresRepeatedFacts(t *testing.T) {
	record := Fact{ID: "R0", Kind: "record", Content: "联调完成", Status: "验收 待确认"}
	family := FamilyDigest("unit", Input{Facts: []Fact{record}})
	if family == "" {
		t.Fatal("应识别单条事实")
	}
	var in Input
	for i := 1; i <= 20; i++ {
		record.ID = "R" + strconv.Itoa(i)
		record.Status = "\t验收" + strings.Repeat(" ", i) + "待确认　\n"
		in.Facts = append(in.Facts, record)
		if FamilyDigest("unit", in) != family {
			t.Fatalf("同一事实重复 %d 次并调整状态空白后不应改变题族", i)
		}
	}
	record.ID = "R21"
	in.Facts = append(in.Facts, record)
	if FamilyDigest("unit", in) != "" {
		t.Fatal("应先校验原始材料数量，不能先去重再绕过选材上限")
	}
}
