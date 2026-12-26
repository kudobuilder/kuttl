package report

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTestReporterTimes(t *testing.T) {
	run := func(granularity string) *Testsuite {
		var suite *Testsuite
		synctest.Test(t, func(*testing.T) {
			suite = NewSuite("suite", granularity)
			reporter := suite.NewTestReporter("test")
			for _, duration := range []time.Duration{0, 2 * time.Second, 500 * time.Millisecond} {
				reporter.Step("step " + duration.String())
				time.Sleep(duration)
			}
			reporter.Done()
			suite.summarize()
		})
		return suite
	}

	t.Run("step granularity", func(t *testing.T) {
		suite := run("step")

		require.Len(t, suite.SubSuites, 1)
		assert.Equal(t, "2.500", suite.SubSuites[0].Time)

		times := map[string]string{}
		starts := map[string]time.Duration{}
		for _, testcase := range suite.SubSuites[0].Testcases {
			times[testcase.Name] = testcase.Time
			starts[testcase.Name] = testcase.Timestamp.Sub(suite.Timestamp)
		}
		assert.Equal(t, map[string]string{"step 0s": "0.000", "step 2s": "2.000", "step 500ms": "0.500"}, times)
		assert.Equal(t, map[string]time.Duration{"step 0s": 0, "step 2s": 0, "step 500ms": 2 * time.Second}, starts)
	})

	t.Run("test granularity", func(t *testing.T) {
		suite := run("test")

		require.Len(t, suite.Testcases, 1)
		assert.Equal(t, "2.500", suite.Testcases[0].Time)
		assert.Equal(t, "2.500", suite.Time)
	})
}
