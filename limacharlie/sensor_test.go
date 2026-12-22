package limacharlie

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSensorInfo(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	// List all sensors.
	sensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}
	if len(sensors) == 0 {
		t.Error("no sensors listed")
		return
	}
	sid := ""
	for _, s := range sensors {
		sid = s.SID
		if s.Hostname == "" {
			t.Errorf("missing sensor info: %+v", s)
		}
		if s.OID == "" {
			t.Errorf("missing sensor info: %+v", s)
		}
		if s.SID == "" {
			t.Errorf("missing sensor info: %+v", s)
		}
		if s.Platform == 0 {
			t.Errorf("missing sensor info: %+v", s)
		}
		if s.Architecture == 0 {
			t.Errorf("missing sensor info: %+v", s)
		}
		if s.Organization == nil {
			t.Errorf("missing sensor info: %+v", s)
		}
		if s.LastError != nil {
			t.Errorf("missing sensor info: %+v", s)
		}
	}

	// Get a single sensor.
	s := org.GetSensor(sid).Update()
	if s.Hostname == "" {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.OID == "" {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.IID == "" {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.SID == "" {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.Platform == 0 {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.Architecture == 0 {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.Organization == nil {
		t.Errorf("missing sensor info: %+v", s)
	}
	if s.LastError != nil {
		t.Errorf("missing sensor info: %+v", s)
	}
}

func TestSensorIsolation(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	sensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}
	if len(sensors) == 0 {
		t.Error("no sensors listed")
		return
	}
	var sensor *Sensor
	for _, s := range sensors {
		if s.Platform != Platforms.Linux {
			continue
		}
		sensor = s
		break
	}

	if err := sensor.IsolateFromNetwork(); err != nil {
		t.Errorf("failed isolating: %v", err)
	}
	if err := sensor.RejoinNetwork(); err != nil {
		t.Errorf("failed rejoining: %v", err)
	}
}

func TestSensorTags(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	sensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}
	if len(sensors) == 0 {
		t.Error("no sensors listed")
		return
	}
	var sensor *Sensor
	for _, s := range sensors {
		if s.Platform != Platforms.Linux {
			continue
		}
		sensor = s
		break
	}

	tags, err := sensor.GetTags()
	if err != nil {
		t.Errorf("GetTags: %v", err)
	}
	if len(tags) != 0 {
		t.Errorf("test expects no default tags: %v", tags)
		return
	}

	if err := sensor.AddTag("ttt", 30*time.Second); err != nil {
		t.Errorf("AddTag: %v", err)
	}

	time.Sleep(2 * time.Second)

	tags, err = sensor.GetTags()
	if err != nil {
		t.Errorf("GetTags: %v", err)
	}
	if len(tags) != 1 {
		t.Errorf("unexpected tags: %v", tags)
		return
	}
	if tags[0].Tag != "ttt" || tags[0].By == "" || tags[0].AddedTS == "" {
		t.Errorf("unexpected tags: %v", tags)
	}

	allTags, err := org.GetAllTags()
	if err != nil {
		t.Errorf("failed to get all tags: %v", err)
	}
	if len(allTags) == 0 {
		t.Errorf("unexpected all tags: %v", allTags)
	}

	if err := sensor.RemoveTag("ttt"); err != nil {
		t.Errorf("RemoveTag: %v", err)
	}

	time.Sleep(2 * time.Second)

	tags, err = sensor.GetTags()
	if err != nil {
		t.Errorf("GetTags: %v", err)
	}
	if len(tags) != 0 {
		t.Errorf("unexpected tags: %v", tags)
		return
	}
}

func TestSensorTask(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	org = org.WithInvestigationID("testinv")

	sensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}
	if len(sensors) == 0 {
		t.Error("no sensors listed")
		return
	}
	var sensor *Sensor
	for _, s := range sensors {
		if s.Platform != Platforms.Linux {
			continue
		}
		// Some sensors of the organization can be offline, and those take no task.
		if isOnline, err := s.IsOnline(); err != nil || !isOnline {
			continue
		}
		sensor = s
		break
	}
	if sensor == nil {
		t.Fatal("no online Linux sensor")
	}

	if sensor.InvestigationID != "testinv" {
		t.Errorf("InvID not propagated: %s", sensor.InvestigationID)
	}

	if err := sensor.Task("os_version"); err != nil {
		t.Errorf("Task: %v", err)
	}
}

func TestSearchByTag(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	sensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}
	if len(sensors) == 0 {
		t.Error("no sensors listed")
		return
	}
	var sensor *Sensor
	for _, s := range sensors {
		sensor = s
		break
	}
	if err := sensor.AddTag("test", 30*time.Second); err != nil {
		t.Errorf("AddTag: %v", err)
	}

	defer func() {
		if err := sensor.RemoveTag("test"); err != nil {
			t.Errorf("RemoveTag: %v", err)
		}
	}()

	time.Sleep(2 * time.Second) // ensure models has time to flush as this is a list call

	// List all sensors.
	sensorsWithTag, err := org.GetSensorsWithTag("test")
	if err != nil {
		t.Errorf("GetSensorsWithTag: %v", err)
	}
	if len(sensorsWithTag) == 0 {
		t.Error("no sensors found")
		return
	}
	for sid, tags := range sensorsWithTag {
		if sid == "" {
			t.Error("missing sid")
		}
		if len(tags) == 0 {
			t.Error("missing tags")
		}
		if tags[0] != "test" {
			t.Errorf("unexpected tag: %+v", tags)
		}
	}
}

func TestActive(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	sensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}
	if len(sensors) == 0 {
		t.Error("no sensors listed")
		return
	}

	sids := []string{}
	for s, d := range sensors {
		if d.Platform == Platforms.Linux {
			sids = append(sids, s)
		}
	}

	active, err := org.ActiveSensors(sids)
	if err != nil {
		t.Errorf("ActiveSensors (expected %v): %v", sids, err)
	}
	if len(active) != len(sids) {
		t.Errorf("unexpected number of active sensors: %#v", active)
	}
	// Some sensors of the organization can be offline, but one must be online.
	sid := ""
	for s, isActive := range active {
		if isActive {
			sid = s
			break
		}
	}
	if sid == "" {
		t.Fatalf("no online Linux sensor: %#v", active)
	}
	if isOnline, err := org.GetSensor(sid).IsOnline(); !isOnline || err != nil {
		t.Errorf("expected sensor to be online: %v", err)
	}
}

func TestSensor_Request(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a).WithInvestigationID("test-cicd-request")
	defer org.Close()

	// List all sensors to find an online one
	sensors, err := org.ListSensors()
	require.NoError(t, err)
	require.NotEmpty(t, sensors, "no sensors found")

	// Find an online Linux sensor
	var targetSID string
	for sid, sensor := range sensors {
		if sensor.Platform == Platforms.Linux {
			isOnline, err := sensor.IsOnline()
			if err == nil && isOnline {
				targetSID = sid
				break
			}
		}
	}
	require.NotEmpty(t, targetSID, "no online Linux sensor found")

	// Create a sensor instance
	sensor := org.GetSensor(targetSID)
	require.NotNil(t, sensor)

	// Make organization interactive
	err = org.MakeInteractive()
	require.NoError(t, err)

	// Send a request and get FutureResults
	future, err := sensor.Request("os_version")
	require.NoError(t, err)
	require.NotNil(t, future)
	// Note: future will be cleaned up by org.Close() via Spout.Shutdown()

	// Wait for response with timeout
	resp, err := future.GetWithTimeout(30 * time.Second)
	require.NoError(t, err)
	require.NotNil(t, resp)

	// Verify response structure
	if m, ok := resp.(map[string]interface{}); ok {
		// Check for expected fields in system info
		require.Contains(t, m, "event")
		require.NotEmpty(t, m["event"])
	} else {
		t.Errorf("unexpected response type: %T", resp)
	}
}

func TestListSensorsOnlineOnly(t *testing.T) {
	a := assert.New(t)
	org := getTestOrgFromEnv(a)

	// List all sensors
	allSensors, err := org.ListSensors()
	if err != nil {
		t.Errorf("ListSensors: %v", err)
	}

	// List only online sensors
	onlineSensors, err := org.ListSensors(ListSensorsOptions{
		OnlineOnly: true,
	})
	if err != nil {
		t.Errorf("ListSensors with OnlineOnly: %v", err)
	}

	// The number of online sensors should be less than or equal to all sensors
	if len(onlineSensors) > len(allSensors) {
		t.Errorf("online sensors (%d) should not exceed all sensors (%d)", len(onlineSensors), len(allSensors))
	}

	// Verify that all returned sensors are actually online
	for sid := range onlineSensors {
		isOnline, err := org.ActiveSensors([]string{sid})
		if err != nil {
			t.Errorf("failed to check online status for %s: %v", sid, err)
			continue
		}
		if !isOnline[sid] {
			t.Errorf("sensor %s reported as online but is actually offline", sid)
		}
	}
}
