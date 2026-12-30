package awssig

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// AWS's published "get-vanilla" SigV4 test vector (aws-c-auth test suite).
func TestSignVector(t *testing.T) {
	r, err := http.NewRequest("GET", "https://example.amazonaws.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	Sign(r, nil, "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "us-east-1", "service", time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, " +
		"Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := r.Header.Get("Authorization"); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

// A content type that is sent is signed with the request.
func TestContentTypeIsSigned(t *testing.T) {
	r, _ := http.NewRequest("POST", "https://ec2.eu-central-1.amazonaws.com/", nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	Sign(r, []byte("Action=DescribeAddresses"), "AKIDEXAMPLE", "secret", "eu-central-1", "ec2", time.Unix(0, 0))
	if got := r.Header.Get("Authorization"); !strings.Contains(got, "SignedHeaders=content-type;host;x-amz-date,") {
		t.Fatal(got)
	}
}
