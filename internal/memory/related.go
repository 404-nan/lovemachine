package memory

import "sort"

type RelatedOptions struct {
	IndexPath string
	Limit     int
}

type RelatedLine struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Text    string `json:"text"`
	Date    int    `json:"date,omitempty"`
	Retired bool   `json:"retired,omitempty"`
}

type RelatedNeighbor struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type RelatedResult struct {
	Name      string            `json:"name"`
	Lines     []RelatedLine     `json:"lines"`
	Neighbors []RelatedNeighbor `json:"neighbors"`
	NotFound  bool              `json:"not_found"`
}

func relatedLookupName(name string) (string, error) {
	names, err := entityNames(name)
	if err != nil {
		return "", err
	}
	if len(names) != 0 {
		return names[0], nil
	}
	return normalizeEntityName(name), nil
}

func Related(repo, name string, opt RelatedOptions) (RelatedResult, error) {
	lookup, err := relatedLookupName(name)
	if err != nil {
		return RelatedResult{}, err
	}
	out := RelatedResult{Name: lookup, Lines: []RelatedLine{}, Neighbors: []RelatedNeighbor{}, NotFound: true}
	if lookup == "" {
		return out, nil
	}
	if opt.IndexPath == "" {
		opt.IndexPath = DefaultIndexPath(repo)
	}
	if opt.Limit <= 0 {
		opt.Limit = 20
	}
	db, err := openIndex(opt.IndexPath)
	if err != nil {
		return out, err
	}
	defer db.Close()
	if _, err := refresh(db, repo, IndexStats{}); err != nil {
		return out, err
	}
	rows, err := db.Query(`select lines.id, lines.file, lines.line, lines.text, lines.date, lines.wdate
		from ent join lines on lines.id=ent.id
		where ent.name=?
		order by max(lines.date,lines.wdate) desc, lines.file, lines.line
		limit ?`, lookup, opt.Limit)
	if err != nil {
		return out, err
	}
	type relatedRow struct {
		id   int64
		line RelatedLine
	}
	var relatedRows []relatedRow
	for rows.Next() {
		var id int64
		var line RelatedLine
		var date, wdate int
		if err := rows.Scan(&id, &line.File, &line.Line, &line.Text, &date, &wdate); err != nil {
			rows.Close()
			return out, err
		}
		line.Date = effectiveLineDate(date, wdate)
		line.Retired = isRetiredLine(line.Text)
		relatedRows = append(relatedRows, relatedRow{id: id, line: line})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	neighborCount := map[string]int{}
	for _, row := range relatedRows {
		out.Lines = append(out.Lines, row.line)
		names, err := lineEntityNames(db, row.id)
		if err != nil {
			return out, err
		}
		for neighbor := range names {
			if neighbor != lookup {
				neighborCount[neighbor]++
			}
		}
	}
	neighbors := make([]RelatedNeighbor, 0, len(neighborCount))
	for neighbor, count := range neighborCount {
		neighbors = append(neighbors, RelatedNeighbor{Name: neighbor, Count: count})
	}
	sort.Slice(neighbors, func(i, j int) bool {
		if neighbors[i].Count != neighbors[j].Count {
			return neighbors[i].Count > neighbors[j].Count
		}
		return neighbors[i].Name < neighbors[j].Name
	})
	if len(neighbors) > 15 {
		neighbors = neighbors[:15]
	}
	out.Neighbors = neighbors
	out.NotFound = len(out.Lines) == 0
	return out, nil
}
