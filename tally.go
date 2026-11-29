package main

import (
	"math/big"
	"slices"
)

// BallotScores is one voter's scores: entry ID -> category ID -> score.
type BallotScores map[string]map[string]Score

// Slot names one score on a ballot.
type Slot struct {
	Entry    string `json:"entry"`
	Category string `json:"category"`
}

// Missing lists the scores b still needs, in ballot order (entries in
// contest order, categories in Categories order).
func (b BallotScores) Missing(c Contest) []Slot {
	var out []Slot
	for _, e := range c.Entries {
		for _, cat := range Categories {
			if b[e.ID][cat.ID].IsZero() {
				out = append(out, Slot{e.ID, cat.ID})
			}
		}
	}
	return out
}

// Complete reports whether b has every score for contest c.
func (b BallotScores) Complete(c Contest) bool {
	return len(b.Missing(c)) == 0
}

// Standing is one entry's place in an award.
type Standing struct {
	Entry string `json:"entry"`
	Score string `json:"score"` // exact sum, e.g. "97.1415"
	Rank  int    `json:"rank"`  // 1 = winner; tied entries share a rank (1, 1, 3)
}

// Award is the overall result or one category's result.
type Award struct {
	Category  string     `json:"category"` // "" for the overall award
	Title     string     `json:"title"`
	Winners   []string   `json:"winners"`   // entry IDs; more than one means a tie
	Standings []Standing `json:"standings"` // best first; ties in contest order
}

// EntryTotals is one row of the full scoreboard.
type EntryTotals struct {
	Entry      string            `json:"entry"`
	ByCategory map[string]string `json:"byCategory"` // category ID -> exact sum
	Total      string            `json:"total"`
}

type Results struct {
	Ballots    int           `json:"ballots"` // complete ballots counted
	Overall    Award         `json:"overall"`
	Categories []Award       `json:"categories"` // in Categories order
	Scoreboard []EntryTotals `json:"scoreboard"` // in overall standings order
}

// Tally adds up every complete ballot exactly. A category's score is the
// sum of that category's scores across ballots; the overall score is the
// sum of the three categories, equally weighted. Incomplete ballots are
// skipped.
func Tally(c Contest, ballots []BallotScores) Results {
	sums := make(map[string]map[string]*big.Rat, len(c.Entries)) // entry -> category -> sum
	totals := make(map[string]*big.Rat, len(c.Entries))
	for _, e := range c.Entries {
		sums[e.ID] = map[string]*big.Rat{}
		for _, cat := range Categories {
			sums[e.ID][cat.ID] = new(big.Rat)
		}
		totals[e.ID] = new(big.Rat)
	}

	counted := 0
	for _, b := range ballots {
		if !b.Complete(c) {
			continue
		}
		counted++
		for _, e := range c.Entries {
			for _, cat := range Categories {
				v := b[e.ID][cat.ID].Rat()
				sums[e.ID][cat.ID].Add(sums[e.ID][cat.ID], v)
				totals[e.ID].Add(totals[e.ID], v)
			}
		}
	}

	res := Results{Ballots: counted}
	res.Overall = award(c, "", "Overall winner", totals)
	for _, cat := range Categories {
		bySum := make(map[string]*big.Rat, len(c.Entries))
		for _, e := range c.Entries {
			bySum[e.ID] = sums[e.ID][cat.ID]
		}
		res.Categories = append(res.Categories, award(c, cat.ID, cat.Award, bySum))
	}
	for _, s := range res.Overall.Standings {
		row := EntryTotals{Entry: s.Entry, ByCategory: map[string]string{}, Total: s.Score}
		for _, cat := range Categories {
			row.ByCategory[cat.ID] = FormatDecimal(sums[s.Entry][cat.ID])
		}
		res.Scoreboard = append(res.Scoreboard, row)
	}
	return res
}

// award ranks entries by score, highest first. Equal scores share a rank
// and keep contest order; every entry with rank 1 is a winner.
func award(c Contest, category, title string, score map[string]*big.Rat) Award {
	order := make([]string, len(c.Entries))
	for i, e := range c.Entries {
		order[i] = e.ID
	}
	slices.SortStableFunc(order, func(a, b string) int {
		return score[b].Cmp(score[a])
	})

	a := Award{Category: category, Title: title}
	for i, id := range order {
		rank := i + 1
		if i > 0 && score[id].Cmp(score[order[i-1]]) == 0 {
			rank = a.Standings[i-1].Rank
		}
		a.Standings = append(a.Standings, Standing{Entry: id, Score: FormatDecimal(score[id]), Rank: rank})
		if rank == 1 {
			a.Winners = append(a.Winners, id)
		}
	}
	return a
}
