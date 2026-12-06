package pine

import "errors"

var backPhoto = File{ID: 7, Name: "back.jpg", Size: 100, MIME: "image/jpeg"}

func (s *ProgramSuite) mountCapture() {
	s.mountWith(captureSource, map[string]string{"upload-url": "/items/42/photos"})
}

func (s *ProgramSuite) pickBack() {
	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{Files: []File{backPhoto}}))
}

func (s *ProgramSuite) TestFormReadsItsFlagsAndLabelsItsInput() {
	s.mountWith(formSource, map[string]string{"name": "Ada"})

	s.Equal(
		`<ul><li><label>Name<input id="name" type="text" value="Ada" data-on-input="0.0.0.1"></label></li>`+
			`<li><label><input type="checkbox" data-on-change="0.1.0.0">Agree</label></li></ul>`,
		s.rec.HTML("app"),
	)
}

func (s *ProgramSuite) TestFormInputKeepsTheFieldItTypesInto() {
	s.mount(formSource)

	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "input", Event{Value: "Grace"}))

	s.Equal([]string{`input set value="Grace"`}, s.rec.Ops())
}

func (s *ProgramSuite) TestFormChangeAddsAndRemovesARow() {
	s.mount(formSource)
	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "input", Event{Value: "Grace"}))
	s.rec.Ops()

	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{Checked: true}))
	s.Contains(s.rec.HTML("app"), `<li><img src="/hello.png" alt="Hello Grace"></li>`)

	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{}))
	s.NotContains(s.rec.HTML("app"), `<img`)
}

func (s *ProgramSuite) TestCaptureListsEveryShotWithACameraInput() {
	s.mountCapture()

	html := s.rec.HTML("app")
	for _, shot := range []string{"Front", "Back", "Tag", "Fabric label", "Flaws"} {
		s.Contains(html, `<label>Take the `+shot+` photo<input type="file" accept="image/*" capture="environment"`)
	}
	s.Contains(html, `<p role="status">0 of 5 uploaded.</p>`)
}

func (s *ProgramSuite) TestCaptureRefusesAPageWithNoUploadAddress() {
	s.mount(captureSource)

	s.Contains(s.rec.HTML("app"), `<p role="alert">This page was given no upload address`)
}

func (s *ProgramSuite) TestCapturePickPreviewsAndUploadsThePhoto() {
	s.mountCapture()

	s.pickBack()

	s.Equal([]UploadRequest{{FileID: 7, URL: "/items/42/photos", Field: "back"}}, s.rec.Uploads())
	html := s.rec.HTML("app")
	s.Contains(html, `<img src="blob:recorder/7" alt="Your Back photo">`)
	s.Contains(html, `<label>Retake the Back photo`)
	s.Contains(html, `<p role="status">Uploading <progress value="0" max="100"></progress></p>`)
}

func (s *ProgramSuite) TestCaptureProgressTouchesOnlyTheBar() {
	s.mountCapture()
	s.pickBack()
	s.rec.Ops()

	s.Require().NoError(s.rec.ReportUpload(7, UploadState{Loaded: 40, Total: 100}))

	s.Equal([]string{`progress set value="40"`}, s.rec.Ops())
}

func (s *ProgramSuite) TestCaptureCountsAFinishedUpload() {
	s.mountCapture()
	s.pickBack()

	s.Require().NoError(s.rec.ReportUpload(7, UploadState{Status: 201, Done: true}))

	html := s.rec.HTML("app")
	s.Contains(html, `<p role="status">Uploaded.</p>`)
	s.Contains(html, `<p role="status">1 of 5 uploaded.</p>`)
	s.Require().ErrorContains(s.rec.ReportUpload(7, UploadState{Done: true}), "no upload of file 7 is running")
}

func (s *ProgramSuite) TestCaptureShowsAFailedUploadAndRetriesIt() {
	s.mountCapture()
	s.pickBack()

	s.Require().NoError(s.rec.ReportUpload(7, UploadState{Status: 500, Err: errors.New("the server answered 500")}))

	s.Contains(s.rec.HTML("app"), `<p role="alert">Upload failed: the server answered 500. <button type="button"`)

	s.click("button[0]")

	s.Len(s.rec.Uploads(), 2)
	s.Contains(s.rec.HTML("app"), `<p role="status">Uploading `)
	s.Empty(s.rec.Errors())
}
