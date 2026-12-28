package proofread_test

import (
	"fmt"

	"github.com/egladman/magus/libs/proofread"
)

func ExampleVoiceModel_Compare() {
	// Synthetic labels demonstrate the API. They describe no actual readers.
	var labels []proofread.VoiceLabel
	for _, item := range []string{"map", "key", "pump", "pan", "lid", "timer"} {
		labels = append(labels, proofread.VoiceLabel{
			VoicePair: proofread.VoicePair{
				Locale: "en", Setting: "chat",
				A: "Check the " + item + ".", B: "Please check the " + item + ".",
			},
			Question: "warmth", Source: "reader", Answer: "B",
		})
	}

	model, err := proofread.FitVoicePairs(labels, 1, 0.7)
	if err != nil {
		panic(err)
	}

	pair := proofread.VoicePair{Locale: "en", Setting: "chat", A: "Check the door.", B: "Please check the door."}
	out, err := model.Compare(pair, "more")
	if err != nil {
		panic(err)
	}
	if out.SuggestB {
		fmt.Println(pair.B)
	}

	// Output: Please check the door.
}
