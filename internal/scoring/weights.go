package scoring

import (
	"context"
	"encoding/json"
	"log"

	"github.com/bboro/sidedoor/internal/store"
)

// Priorities is the canonical ordered list of priority labels.
var Priorities = []string{"comp", "equity", "learning", "mission", "team", "brand"}

// DefaultPriorityOrder is the default ranking (index 0 = highest priority).
var DefaultPriorityOrder = []string{"learning", "comp", "mission", "equity", "team", "brand"}

const prioritySettingKey = "priority_order"

// WeightsFromRanking converts an ordered list of priority labels to a
// map of label → weight. Rank 1 gets weight 6, rank 2 gets 5, ..., rank 6 gets 1.
// Weights are normalized to sum to 1.0.
func WeightsFromRanking(ranked []string) map[string]float64 {
	n := len(ranked)
	weights := make(map[string]float64, n)
	total := 0.0
	for i, label := range ranked {
		w := float64(n - i)
		weights[label] = w
		total += w
	}
	// Normalize
	if total > 0 {
		for k := range weights {
			weights[k] /= total
		}
	}
	return weights
}

// LoadPriorityOrder loads the ranked priority list from the settings table.
// Falls back to DefaultPriorityOrder if not set.
func LoadPriorityOrder(ctx context.Context, q *store.Queries) []string {
	val, err := q.GetSetting(ctx, prioritySettingKey)
	if err != nil {
		log.Printf("scoring: LoadPriorityOrder: %v — using default", err)
		return DefaultPriorityOrder
	}

	var ranked []string
	if err := json.Unmarshal([]byte(val), &ranked); err != nil {
		log.Printf("scoring: LoadPriorityOrder: JSON parse error: %v — using default", err)
		return DefaultPriorityOrder
	}
	if len(ranked) == 0 {
		return DefaultPriorityOrder
	}
	return ranked
}

// SavePriorityOrder saves the ranked priority list to the settings table as JSON.
func SavePriorityOrder(ctx context.Context, q *store.Queries, ranked []string) error {
	data, err := json.Marshal(ranked)
	if err != nil {
		return err
	}
	return q.SetSetting(ctx, prioritySettingKey, string(data))
}
