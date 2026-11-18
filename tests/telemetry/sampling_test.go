package telemetry_test

import (
	"testing"

	"infra-mail-delivery-relay/internal/telemetry"
	"infra-mail-delivery-relay/tests/testutil"
)

func TestTraceSampleBucketSharedFixtures(t *testing.T) {
	for _, fixture := range testutil.TraceBucketFixtures() {
		t.Run(fixture.Name, func(t *testing.T) {
			bucket := telemetry.TraceSampleBucket(fixture.DomainPrefix, fixture.StableID)
			if bucket != fixture.Bucket {
				t.Fatalf("bucket = %d, want %d", bucket, fixture.Bucket)
			}
			if bucket < 0 || bucket > 9999 {
				t.Fatalf("bucket out of range: %d", bucket)
			}
			if repeated := telemetry.TraceSampleBucket(fixture.DomainPrefix, fixture.StableID); repeated != bucket {
				t.Fatalf("repeated bucket = %d, first bucket = %d", repeated, bucket)
			}
		})
	}
}
