package phoneenv

import (
	"slices"
	"testing"
)

func TestMergeOnlyChangesThisLaunch(t *testing.T) {
	base := []string{"HOME=/home", "MODE=old", "MODE=older", "OTHER=a=b"}
	got := merge(base, map[string]string{"MODE": "new=value"})
	if !slices.Equal(got, []string{"HOME=/home", "OTHER=a=b", "MODE=new=value"}) {
		t.Fatal("launch did not replace all occurrences of the overridden variable")
	}
	if !slices.Equal(base, []string{"HOME=/home", "MODE=old", "MODE=older", "OTHER=a=b"}) {
		t.Fatal("modified the inherited environment")
	}
}
