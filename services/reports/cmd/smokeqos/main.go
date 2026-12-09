// Command smokeqos prints the GetCallQuality totals for one account as a
// stable key=value line, so ops/smoke.sh can compare gRPC against the HTTP JSON
// and CSV exports of the same window.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pb "omnifoni/reports/gen/reportspb"
)

func main() {
	addr := "localhost:50061"
	if v := os.Getenv("REPORTS_ADDR"); v != "" {
		addr = v
	}
	from, to, account := os.Getenv("SMOKE_QOS_FROM"), os.Getenv("SMOKE_QOS_TO"), os.Getenv("SMOKE_QOS_ACCOUNT")
	if from == "" || to == "" || account == "" {
		fmt.Fprintln(os.Stderr, "SMOKE_QOS_FROM, SMOKE_QOS_TO and SMOKE_QOS_ACCOUNT are required")
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "dial:", err)
		os.Exit(1)
	}
	defer conn.Close()

	resp, err := pb.NewReportsClient(conn).GetCallQuality(ctx, &pb.GetCallQualityRequest{
		Filter:  &pb.CdrFilter{AccountIds: []string{account}, From: from, To: to},
		GroupBy: pb.GroupBy_ACCOUNT,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "get call quality:", err)
		os.Exit(1)
	}
	t := resp.GetTotals()
	fmt.Printf("attempts=%d answered=%d unanswered=%d unknown=%d known=%d asr=%s acd=%s pdd_avg=%s pdd95=%s\n",
		t.GetAttempts(), t.GetAnsweredCalls(), t.GetUnansweredCalls(), t.GetUnknownCalls(),
		t.GetKnownAttempts(), optFloat(t.Asr), optFloat(t.AcdSeconds),
		optFloat(t.PddAvgMs), optInt(t.PddP95Ms))
}

func optFloat(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'g', -1, 64)
}

func optInt(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}
