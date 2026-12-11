package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestTMFAlarmRead(t *testing.T) {
	h := newAssuranceHandler(t)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfAlarmBase, "", "", ""), http.StatusUnauthorized)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfAlarmBase, "reseller", "", ""), http.StatusForbidden)

	serviceSpecID, _ := seedTMFServices(t, h)
	service := createInventoryRecord(t, h, "/services",
		fmt.Sprintf(`{"name":"Alarmed service","service_specification_id":%q,"tenant_id":%q}`, serviceSpecID, testTenantA))
	serviceID := recordString(service, "service_id")

	raised := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	critical := createAlarmForTest(t, h, alarmInput{Source: "tmf-test", ExternalEventID: "ev-1",
		TenantID: testTenantA, CorrelationKey: "k1", Severity: "critical", Message: "link down",
		RaisedAt: raised}, http.StatusCreated)
	withService := createAlarmForTest(t, h, alarmInput{Source: "tmf-test", ExternalEventID: "ev-2",
		TenantID: testTenantA, CorrelationKey: "k2", Severity: "info", Message: "degraded",
		ServiceID: serviceID, RaisedAt: raised.Add(time.Minute)}, http.StatusCreated)

	w := doTMF(t, h, "GET", tmfAlarmBase, "admin", "", "")
	if w.Code != http.StatusOK || w.Header().Get("X-Total-Count") != "2" {
		t.Fatalf("list = %d, count %q: %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
	var alarms []tmfAlarm
	decodeTMF(t, w, &alarms)
	if len(alarms) != 2 || alarms[0].Type != "Alarm" || alarms[0].AlarmState != "raised" {
		t.Fatalf("alarms = %+v", alarms)
	}
	if alarms[1].PerceivedSeverity != "warning" || alarms[1].AlarmedObject.ID != serviceID ||
		alarms[1].AlarmedObject.Type != "Service" || alarms[1].AlarmType != "qualityOfServiceAlarm" {
		t.Fatalf("service alarm = %+v", alarms[1])
	}
	if alarms[0].PerceivedSeverity != "critical" || alarms[0].AlarmedObject.Type != "AlarmGroup" {
		t.Fatalf("group alarm = %+v", alarms[0])
	}

	w = doTMF(t, h, "GET", tmfAlarmBase+"?perceivedSeverity=critical", "admin", "", "")
	decodeTMF(t, w, &alarms)
	if len(alarms) != 1 || alarms[0].ID != critical.AlarmID {
		t.Fatalf("severity filter = %+v", alarms)
	}
	w = doTMF(t, h, "GET", tmfAlarmBase+"?serviceId="+serviceID, "admin", "", "")
	decodeTMF(t, w, &alarms)
	if len(alarms) != 1 || alarms[0].ID != withService.AlarmID {
		t.Fatalf("service filter = %+v", alarms)
	}
	assertTMFFailing(t, doTMF(t, h, "GET", tmfAlarmBase+"?perceivedSeverity=bogus", "admin", "", ""),
		http.StatusBadRequest)
	assertTMFFailing(t, doTMF(t, h, "GET", tmfAlarmBase+"?alarmState=bogus", "admin", "", ""),
		http.StatusBadRequest)

	// Clearing the alarm is visible through the read API.
	if w := doJSON(t, h, "POST", "/alarms/"+critical.AlarmID+"/clear", "admin", ""); w.Code != http.StatusOK {
		t.Fatalf("clear = %d: %s", w.Code, w.Body.String())
	}
	w = doTMF(t, h, "GET", tmfAlarmBase+"?alarmState=cleared", "admin", "", "")
	decodeTMF(t, w, &alarms)
	if len(alarms) != 1 || alarms[0].ID != critical.AlarmID || alarms[0].AlarmClearedTime == nil {
		t.Fatalf("cleared filter = %+v", alarms)
	}

	w = doTMF(t, h, "GET", tmfAlarmBase+"/"+critical.AlarmID, "admin", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", w.Code, w.Body.String())
	}
	assertTMFFailing(t, doTMF(t, h, "GET", tmfAlarmBase+"/11111111-1111-4111-8111-111111111111", "admin", "", ""),
		http.StatusNotFound)
}
