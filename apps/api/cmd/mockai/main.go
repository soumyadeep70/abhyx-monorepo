// Command mockai is a deterministic stand-in for the AI microservice, for
// local development and demos (the original repo referenced one but did not
// ship it). It implements exactly the endpoints the backend calls.
package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /resume/analyze", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ResumeText    string `json:"resume_text"`
			TargetCompany string `json:"target_company"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		score := 55.0 + float64(len(in.ResumeText)%40)
		present := []string{}
		for _, k := range []string{"python", "java", "sql", "react", "docker"} {
			if strings.Contains(strings.ToLower(in.ResumeText), k) {
				present = append(present, k)
			}
		}
		writeJSON(w, map[string]any{"ats_score": score, "skills_present": present,
			"skills_missing": []string{"system design"}, "keyword_gaps": []string{"Dynamic Programming", "Graphs"},
			"summary": "Mock analysis of the resume for " + in.TargetCompany})
	})
	mux.HandleFunc("POST /interview/score", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			RoundType string `json:"round_type"`
			Answer    string `json:"answer"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		s := 5.0 + float64(len(in.Answer)%5)
		out := map[string]any{"technical_accuracy": s, "communication_clarity": s, "problem_solving_approach": s - 1,
			"depth_of_knowledge": s - 0.5, "feedback": "Mock feedback.", "follow_up_question": "Can you give a concrete example?"}
		if in.RoundType == "hr" {
			out["hr_readiness"] = s
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("POST /roadmap/generate", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			WeakTopics []string `json:"weak_topics"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		topics := in.WeakTopics
		if len(topics) == 0 {
			topics = []string{"Arrays", "Dynamic Programming"}
		}
		writeJSON(w, map[string]any{"phases": []map[string]any{
			{"phase_number": 1, "title": "Foundations", "topics": topics, "estimated_days": 14, "resources": []string{}},
			{"phase_number": 2, "title": "Practice", "topics": []string{"Graphs"}, "estimated_days": 14, "resources": []string{}},
		}})
	})
	mux.HandleFunc("POST /analytics/weak-topics", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Perf []struct {
				Topic    string  `json:"topic"`
				Accuracy float64 `json:"accuracy"`
			} `json:"topic_performance"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		out := map[string]any{"strong": []string{}, "weak": []string{}, "improving": []string{}, "error_breakdown": map[string]int{}}
		for _, p := range in.Perf {
			k := "improving"
			if p.Accuracy >= 0.75 {
				k = "strong"
			} else if p.Accuracy < 0.5 {
				k = "weak"
			}
			out[k] = append(out[k].([]string), p.Topic)
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("POST /readiness/insights", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"headline": "Keep going", "strengths": []string{"Consistency"}, "risks": []string{"Coding depth"}, "next_actions": []string{"Solve 3 medium problems"}})
	})
	mux.HandleFunc("POST /company/intelligence", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"recent_patterns": []string{}, "commonly_asked_topics": []string{}, "interview_tips": []string{}, "sources": []string{}})
	})

	addr := ":" + envOr("PORT", "9000")
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	log.Println("mock AI service listening on", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
