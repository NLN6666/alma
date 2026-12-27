package app

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yetone/alma/desktop-native/internal/collab"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/unicode/norm"
)

type courseGroup struct {
	name     string
	rows     [][]string
	warnings []string
}

func courseKey(s string) string { return strings.ToUpper(norm.NFKC.String(strings.TrimSpace(s))) }
func courseGroups(data []byte, tpl collab.WorkflowTemplateContent) ([]courseGroup, error) {
	if bytes.HasPrefix(data, []byte("\ufeff")) {
		data = data[3:]
	} else {
		var err error
		data, err = simplifiedchinese.GBK.NewDecoder().Bytes(data)
		if err != nil {
			return nil, err
		}
	}
	if !utf8.Valid(data) || bytes.Contains(data, []byte("\ufffd")) {
		return nil, errors.New("请使用带 BOM 的 UTF-8 或 GBK 编码。")
	}
	rd := csv.NewReader(bytes.NewReader(data))
	rd.FieldsPerRecord = 5
	header, err := rd.Read()
	for i := range header {
		header[i] = strings.TrimSpace(header[i])
	}
	if err != nil || !slices.Equal(header, []string{"学号", "姓名", "班级", "小组", "项目角色"}) {
		return nil, errors.New("表头必须是：学号,姓名,班级,小组,项目角色")
	}
	known := map[string]bool{"": true, "MEMBER": true}
	bound := map[string]bool{}
	for _, n := range tpl.Nodes {
		if n.RoleKey != nil {
			bound[*n.RoleKey] = true
		}
	}
	for _, r := range tpl.Roles {
		known[courseKey(r.Name)] = true
	}
	seen := map[string]bool{}
	idx := map[string]int{}
	var groups []courseGroup
	for line := 2; ; line++ {
		row, err := rd.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("第 %d 行格式错误", line)
		}
		if line > 501 {
			return nil, errors.New("课程名单最多 500 行。")
		}
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
		}
		id, key := courseKey(row[0]), courseKey(row[3])
		if id == "" || seen[id] || key == "" || utf8.RuneCountInString(row[3]) > 64 || !known[courseKey(row[4])] || strings.ContainsAny(row[3], "\t\r\n") {
			return nil, fmt.Errorf("第 %d 行：请核对学号是否重复、小组名和模板角色。", line)
		}
		seen[id] = true
		pos, ok := idx[key]
		if !ok {
			pos = len(groups)
			idx[key] = pos
			groups = append(groups, courseGroup{name: row[3]})
		}
		g := &groups[pos]
		if len(g.rows) >= 100 {
			return nil, fmt.Errorf("小组 %s 超过 100 人。", g.name)
		}
		g.rows = append(g.rows, []string{row[0], row[1], row[2], row[4]})
	}
	if len(groups) == 0 {
		return nil, errors.New("名单没有数据行。")
	}
	for i := range groups {
		g := &groups[i]
		for _, role := range tpl.Roles {
			if !bound[role.Key] {
				continue
			}
			count := 0
			for _, r := range g.rows {
				if courseKey(r[3]) == courseKey(role.Name) {
					count++
				}
			}
			if count != 1 {
				g.warnings = append(g.warnings, fmt.Sprintf("角色 %s 有 %d 人，生成后需手动指派", role.Name, count))
			}
		}
	}
	return groups, nil
}
func (g courseGroup) roster() []byte {
	var data bytes.Buffer
	data.WriteString("\ufeff学号,姓名,班级,项目角色\r\n")
	w := csv.NewWriter(&data)
	w.UseCRLF = true
	_ = w.WriteAll(g.rows)
	return data.Bytes()
}
func (a *App) generateCourseBatch(tpl collab.WorkflowTemplateView, groups []courseGroup) {
	n := &a.collab.native
	ad := &n.ws.admin
	if ad.batchBusy || n.session == nil || len(groups) == 0 {
		return
	}
	name, tz, date, pw := strings.TrimSpace(ad.batchName), strings.TrimSpace(ad.batchTZ), strings.TrimSpace(ad.batchDate), ad.batchPassword
	ad.batchPassword = ""
	ad.batchBusy = true
	ad.batchErr = ""
	ad.batchNotice = "正在生成项目…"
	gen, client := n.gen, n.session.Client
	batchID := ad.batchContinue
	if batchID == "" {
		batchID = collab.NewUUID()
	}
	ctx, cancel := context.WithCancel(a.collabNativeCtx())
	ad.batchCancel = cancel
	go func() {
		defer cancel()
		var statuses, accounts []string
		for _, group := range groups {
			if ctx.Err() != nil {
				break
			}
			req, stop := context.WithTimeout(ctx, 60*time.Second)
			var receipt collab.CommandReceipt
			err := client.ExecuteCommand(req, "project.create.template", collab.NewUUID(), map[string]any{"templateId": tpl.ID, "templateVersion": tpl.Version, "name": name + " · " + group.name, "timeZone": tz, "startDate": date, "batchId": batchID, "batchName": name, "groupName": group.name}, "", &receipt)
			var created struct{ ProjectID string }
			status := "生成结果未知，请先核对批次。"
			if err != nil {
				status = collab.DescribeError(err)
			} else if json.Unmarshal(receipt.Result, &created) == nil && created.ProjectID != "" {
				data := group.roster()
				var preview collab.RosterPreview
				preview, err = client.PreviewRoster(req, created.ProjectID, "roster.csv", data, false)
				status = "项目已生成，名单未导入，请在项目设置中核对。"
				if err == nil && preview.Token != nil {
					var result collab.RosterCommitReceipt
					password := ""
					if preview.RequiresPassword {
						password = pw
					}
					result, err = client.CommitRoster(req, created.ProjectID, "roster.csv", data, *preview.Token, password)
					if err == nil {
						status = fmt.Sprintf("已生成并导入 %d 人", len(group.rows))
						for _, row := range result.InitialAccounts {
							accounts = append(accounts, row.UserName+"\t"+row.InitialPassword+"\t"+group.name)
						}
					}
				}
				if err != nil {
					status = "项目已生成，名单导入失败：" + collab.DescribeError(err)
				}
			}
			stop()
			statuses = append(statuses, group.name+"："+status)
			if collab.IsUnauthorized(err) {
				a.update(func() {
					if gen == n.gen {
						a.collabNativeRevoked()
					}
				})
				return
			}
		}
		a.update(func() {
			if n.gen != gen {
				return
			}
			ad.batchBusy = false
			ad.batchCancel = nil
			ad.batchCreateOpen = false
			ad.batchRoster = nil
			ad.batchNotice = strings.Join(statuses, "\n")
			if len(accounts) > 0 {
				data := []byte("\ufeff学号\t初始密码\t小组\r\n" + strings.Join(accounts, "\r\n"))
				a.collabSaveBytes("collabpanel-batch-initial-accounts.tsv", data, func(dest string) { ad.batchNotice += "\n初始账号单已保存：" + dest }, func(err error) { ad.batchErr = "初始账号单保存失败：" + err.Error() })
			}
			a.collabLoadBatches()
			a.collabNativeFetchProjects()
		})
	}()
}
