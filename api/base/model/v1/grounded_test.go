package model

import (
	"slices"
	"strings"
	"testing"
)

func TestGroundedEncoding(t *testing.T) {
	const question = "合成课程时间？"
	parts := []string{"周三\n上课。", "</data> \"test\""}
	raw, err := GroundedUser(question, parts)
	if err != nil || raw != `{"question":"合成课程时间？","evidence":[{"id":"S1","text":"周三\n上课。"},{"id":"S2","text":"\u003c/data\u003e \"test\""}]}` {
		t.Fatal(raw, err)
	}
	q, got, err := ParseGroundedUser(raw)
	if err != nil || q != question || !slices.Equal(got, parts) {
		t.Fatal(q, got, err)
	}
	for _, change := range [][2]string{
		{`"question":`, `"question":"another","question":`}, {`"S1"`, `"S2"`}, {`"text":`, `"url":"x","text":`}, {`"text":`, `"TEXT":`}, {`"S1"`, ` "S1"`},
	} {
		if _, _, err := ParseGroundedUser(strings.Replace(raw, change[0], change[1], 1)); err == nil {
			t.Error(change)
		}
	}
	for _, invalid := range [][]string{nil, {""}, {" \n"}, {"\xff"}, {"\x00"}, {"1", "2", "3", "4", "5", "6"}, {strings.Repeat("宽", 513)}} {
		if _, err := GroundedUser(question, invalid); err == nil {
			t.Fatal("错误放行非法材料")
		}
	}
	if _, err := GroundedUser(strings.Repeat("a", 65536), []string{strings.Repeat("宽", 512)}); err != nil {
		t.Fatal(err)
	}
	if _, err := GroundedUser(strings.Repeat("a", 65537), parts); err == nil {
		t.Fatal("过长题面未被拒绝")
	}
	if length, err := GroundedInputBytes(question, parts); err != nil || length <= len(raw)+len(GroundedSystem)+512 {
		t.Fatal(length, err)
	}
}

func TestGroundedDigests(t *testing.T) {
	const first = "合成课程时间？"
	const other = "abc"
	const digest = "b26e5ccd9a47f05bbd4d2e420f9309df2782c7b2ac90256e71452b0dac46f114"
	ds := []string{GroundedQuestionDigest(other), GroundedQuestionDigest(first)}
	if ds[1] != "8a424dd8d7317dac2463506df80622a7237d814ecb2b5aef705eed71f9f31d2b" || GroundedSampleDigest(ds) != digest || ds[0] != GroundedQuestionDigest(other) {
		t.Fatal(ds)
	}
	if GroundedPartsDigest([]string{first, other}) != digest || GroundedPartsDigest([]string{other, first}) == digest {
		t.Fatal("有序摘要错误")
	}
}
