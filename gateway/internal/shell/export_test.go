package shell

import "time"

// SetAnswerTime replaces the time that the passkey has to answer.
func (s *Service) SetAnswerTime(d time.Duration) { s.answerTime = d }
