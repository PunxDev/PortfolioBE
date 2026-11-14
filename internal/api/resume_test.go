package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

// These requests are all rejected before the store is used, so they run
// without a database.
func TestResumeSectionValidation(t *testing.T) {
	s := &server{}
	routes := map[string]echo.HandlerFunc{
		"basics":       putSetting(s, basicsSetting, validateBasics),
		"education":    putSetting(s, educationSetting, validateEducation),
		"certificates": putSetting(s, certificatesSetting, validateCertificates),
	}
	cases := []struct{ section, body, wantMsg string }{
		{"basics", `{"nmae": "typo"}`, "nmae"},
		{"basics", `{"url": "javascript:alert(1)"}`, "url"},
		{"basics", `{"email": "Ada <ada@example.com>"}`, "email"},
		{"basics", `{} {}`, "single"},
		{"education", `{"institution": "Not a list"}`, "invalid body"},
		{"education", `[{"area": "No institution"}]`, "education[0].institution"},
		{"education", `[{"institution": "U", "instituton": "typo"}]`, "instituton"},
		{"education", `[{"institution": "U"}, {"institution": "V", "url": "ftp://v.example"}]`, "education[1].url"},
		{"education", `[{"institution": "U", "startDate": "2020/01"}]`, "startDate"},
		{"education", `[{"institution": "U", "startDate": "2020-13"}]`, "startDate"},
		{"education", `[{"institution": "U", "startDate": "2020-02-30"}]`, "startDate"},
		{"education", `[{"institution": "U", "startDate": "2020-05", "endDate": "2019"}]`, "endDate cannot be before"},
		{"certificates", `[{"issuer": "No name"}]`, "certificates[0].name"},
		{"certificates", `[{"name": "  "}]`, "certificates[0].name"},
		{"certificates", `[{"name": "AWS", "date": "May 2021"}]`, "certificates[0].date"},
		{"certificates", `[{"name": "AWS", "url": "/cert"}]`, "certificates[0].url"},
	}
	e := echo.New()
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		err := routes[tc.section](e.NewContext(req, rec))
		he, ok := err.(*echo.HTTPError)
		if !ok || he.Code != http.StatusBadRequest || !strings.Contains(he.Message.(string), tc.wantMsg) {
			t.Errorf("%s %s: got %v, want 400 mentioning %q", tc.section, tc.body, err, tc.wantMsg)
		}
	}
}

func TestResumeValidatorsAccept(t *testing.T) {
	edu := []resumeEducation{
		{Institution: "U", StartDate: "2016", EndDate: "2020-05-15", URL: "https://u.example", Courses: []string{"CS101"}},
		{Institution: "Ongoing", StartDate: "2024-09"},
		{Institution: "Same year", StartDate: "2020-05", EndDate: "2020"},
	}
	if err := validateEducation(edu); err != nil {
		t.Fatal(err)
	}
	if err := validateEducation(nil); err != nil {
		t.Fatal(err)
	}
	certs := []resumeCertificate{{Name: "AWS", Date: "2021-05", Issuer: "Amazon", URL: "https://aws.example"}, {Name: "Undated"}}
	if err := validateCertificates(certs); err != nil {
		t.Fatal(err)
	}
}
