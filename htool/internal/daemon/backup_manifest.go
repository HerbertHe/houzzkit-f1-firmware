package daemon

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/HerbertHe/houzzkit-f1-firmware/htool/internal/portable"
)

// Diagnostic entries share the archive index with actual data. Keep every
// ready item, then fit individual diagnostics and a summary into the space left.
func backupManifestForSources(m portable.Manifest, sources []backupSource) (portable.Manifest, error) {
	m.Items = make([]portable.Item, 0, min(len(sources), portable.MaxItems))
	for _, source := range sources {
		if source.Status == "ready" {
			m.Items = append(m.Items, source.Item)
		}
	}
	ready := len(m.Items)
	encoded, err := json.Marshal(m)
	if err != nil {
		return m, err
	}
	size := len(encoded)
	if ready > portable.MaxItems || size > portable.MaxManifest {
		return m, errors.New("待归档数据本身超过索引容量，请缩小备份范围")
	}

	var addedSizes []int
	for _, source := range sources {
		if source.Status == "ready" {
			continue
		}
		encoded, err := json.Marshal(source.Item)
		if err != nil {
			return m, err
		}
		itemSize := len(encoded)
		if len(m.Items) != 0 {
			itemSize++ // comma between JSON array entries
		}
		if len(m.Items) >= portable.MaxItems || size+itemSize > portable.MaxManifest {
			break
		}
		m.Items = append(m.Items, source.Item)
		size += itemSize
		addedSizes = append(addedSizes, itemSize)
	}
	omitted := len(sources) - len(m.Items)
	if omitted == 0 {
		// Preserve the order used by the unabridged inventory.
		for i, source := range sources {
			m.Items[i] = source.Item
		}
		return m, nil
	}
	for {
		note := fmt.Sprintf("另有 %d 条未覆盖或待核对的记录未逐项列出，请核对项目依赖和容器挂载。", omitted)
		summary := payloadSource("backup-report", "备份缺项汇总", nil).Item
		summary.Status, summary.Note = "unavailable", note
		summaryJSON, err := json.Marshal(summary)
		if err != nil {
			return m, err
		}
		summarySize := len(summaryJSON)
		if len(m.Items) != 0 {
			summarySize++
		}
		if len(m.Items) < portable.MaxItems && size+summarySize <= portable.MaxManifest {
			m.Items = append(m.Items, summary)
			return m, nil
		}
		if len(addedSizes) == 0 {
			// With no spare item slot, retain the summary as a note on a
			// ready item. Diagnostics never make an otherwise valid backup fail.
			if ready != 0 {
				first := m.Items[0]
				if first.Note != "" {
					first.Note += " "
				}
				first.Note += note
				before, _ := json.Marshal(m.Items[0])
				after, _ := json.Marshal(first)
				if size+len(after)-len(before) <= portable.MaxManifest {
					m.Items[0] = first
				}
			}
			return m, nil
		}
		size -= addedSizes[len(addedSizes)-1]
		addedSizes = addedSizes[:len(addedSizes)-1]
		m.Items = m.Items[:len(m.Items)-1]
		omitted++
	}
}
