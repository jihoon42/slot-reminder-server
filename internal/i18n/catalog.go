package i18n

import "strings"

// Message keys used by internal/notify. Every locale in Supported must have
// every key (TestCatalogComplete). Placeholders are written {name}.
const (
	MsgEvalCreatedCorrectorTitle = "eval_created.corrector.title"
	MsgEvalCreatedCorrectorBody  = "eval_created.corrector.body"
	MsgEvalCreatedCorrectedTitle = "eval_created.corrected.title"
	MsgEvalCreatedCorrectedBody  = "eval_created.corrected.body"
	MsgEvalCancelledTitle        = "eval_cancelled.title"
	MsgEvalCancelledBody         = "eval_cancelled.body"
	MsgEvalRescheduledTitle      = "eval_rescheduled.title"
	MsgEvalRescheduledBody       = "eval_rescheduled.body"
	MsgEvalReminderTitle         = "eval_reminder.title"
	MsgEvalReminderCorrectorBody = "eval_reminder.corrector.body"
	MsgEvalReminderCorrectedBody = "eval_reminder.corrected.body"
	MsgSlotReminderTitle         = "slot_reminder.title"
	MsgSlotReminderBody          = "slot_reminder.body"
	MsgConflictTitle             = "conflict.title"
	MsgConflictEvalBody          = "conflict.eval.body"
	MsgConflictWindowBody        = "conflict.window.body"
	MsgDailyDigestTitle          = "daily_digest.title"
	MsgDailyDigestSummary        = "daily_digest.summary"
	MsgDailyDigestEvalLine       = "daily_digest.eval_line"
	MsgDailyDigestWindowLine     = "daily_digest.window_line"
	MsgIntraTokenInvalidTitle    = "intra_token_invalid.title"
	MsgIntraTokenInvalidBody     = "intra_token_invalid.body"
	MsgRoleCorrector             = "role.corrector"
	MsgRoleCorrected             = "role.corrected"
	MsgWhoHidden                 = "who.hidden"
	MsgProjectUnknown            = "project.unknown"

	// Exams (2026-10-14): the reminder, the conflict notice, the notice
	// about a slot open during the exam, the digest line, and the place
	// when the intra names none.
	MsgExamReminderTitle   = "exam_reminder.title"
	MsgExamReminderBody    = "exam_reminder.body"
	MsgExamConflictBody    = "exam_conflict.body"
	MsgExamSlotOpenTitle   = "exam_slot_open.title"
	MsgExamSlotOpenBody    = "exam_slot_open.body"
	MsgDailyDigestExamLine = "daily_digest.exam_line"
	MsgWhereUnknown        = "where.unknown"

	// Calendar feed text (internal/ics).
	MsgICSCalendarName  = "ics.calendar_name"
	MsgICSEvalSummary   = "ics.eval.summary"
	MsgICSCancelled     = "ics.cancelled"
	MsgICSEvalCorrector = "ics.eval.corrector"
	MsgICSEvalCorrected = "ics.eval.corrected"
	MsgICSEvalTeam      = "ics.eval.team"
	MsgICSEvalMark      = "ics.eval.mark"
	MsgICSWindowSummary = "ics.window.summary"
	MsgICSConflicts     = "ics.conflicts"
)

// catalog: locale → key → template. Kept as plain strings on purpose: four
// languages and ~40 keys do not justify a translation framework.
var catalog = map[string]map[string]string{
	"ko": {
		MsgEvalCreatedCorrectorTitle: "평가 예약됨",
		MsgEvalCreatedCorrectorBody:  "{when} · {project} — {who} 팀을 평가합니다",
		MsgEvalCreatedCorrectedTitle: "평가 잡힘",
		MsgEvalCreatedCorrectedBody:  "{when} · {project} — 평가자 {who}",
		MsgEvalCancelledTitle:        "평가 취소됨",
		MsgEvalCancelledBody:         "{when} · {project} 평가가 취소됐습니다",
		MsgEvalRescheduledTitle:      "평가 시간 변경",
		MsgEvalRescheduledBody:       "{project} 평가 시간이 바뀌었습니다: {prev} → {when}",
		MsgEvalReminderTitle:         "{lead} 뒤 평가",
		MsgEvalReminderCorrectorBody: "{when} · {project} — {who} 팀을 평가합니다",
		MsgEvalReminderCorrectedBody: "{when} · {project} — 평가자 {who}",
		MsgSlotReminderTitle:         "{lead} 뒤 열린 슬롯",
		MsgSlotReminderBody:          "{when}부터 {span} 동안 열어 둔 슬롯이 있습니다. 클러스터에 못 가면 지금 닫아 주세요.",
		MsgConflictTitle:             "일정 겹침",
		MsgConflictEvalBody:          "{when} {project} 평가가 다른 일정과 겹칩니다: {titles}",
		MsgConflictWindowBody:        "{when}에 열어 둔 슬롯이 다른 일정과 겹칩니다: {titles}",
		MsgDailyDigestTitle:          "오늘 일정",
		MsgDailyDigestSummary:        "평가 {evals}건 · 열린 슬롯 {windows}개",
		MsgDailyDigestEvalLine:       "{clock} {project} ({role})",
		MsgDailyDigestWindowLine:     "{clock} 열린 슬롯 ({span})",
		MsgIntraTokenInvalidTitle:    "42 로그인 필요",
		MsgIntraTokenInvalidBody:     "42 인트라 연결이 끊겼습니다. 앱을 열어 다시 로그인해 주세요.",
		MsgRoleCorrector:             "평가자",
		MsgRoleCorrected:             "피평가",
		MsgWhoHidden:                 "미공개",
		MsgProjectUnknown:            "평가",
		MsgExamReminderTitle:         "{lead} 뒤 시험",
		MsgExamReminderBody:          "{when} · {name} · {where}",
		MsgExamConflictBody:          "{when} {name} 시험이 다른 일정과 겹칩니다: {titles}",
		MsgExamSlotOpenTitle:         "시험 시간에 열린 슬롯",
		MsgExamSlotOpenBody:          "{when} {name} 시험 시간에 열어 둔 슬롯이 있습니다({wstart}부터 {span}). 예약되면 평가를 취소해야 하니 지금 닫아 주세요.",
		MsgDailyDigestExamLine:       "{clock} {name} (시험)",
		MsgWhereUnknown:              "장소 미정",
		MsgICSCalendarName:           "Telecadeta",
		MsgICSEvalSummary:            "{project} · {role}",
		MsgICSCancelled:              "취소됨",
		MsgICSEvalCorrector:          "{who} 팀을 평가합니다",
		MsgICSEvalCorrected:          "평가자: {who}",
		MsgICSEvalTeam:               "팀: {team}",
		MsgICSEvalMark:               "결과: {mark}",
		MsgICSWindowSummary:          "열린 슬롯 ({span})",
		MsgICSConflicts:              "겹침: {titles}",
	},
	"en": {
		MsgEvalCreatedCorrectorTitle: "Evaluation booked",
		MsgEvalCreatedCorrectorBody:  "{when} · {project} — you evaluate {who}",
		MsgEvalCreatedCorrectedTitle: "Evaluation scheduled",
		MsgEvalCreatedCorrectedBody:  "{when} · {project} — evaluator: {who}",
		MsgEvalCancelledTitle:        "Evaluation cancelled",
		MsgEvalCancelledBody:         "{when} · {project} was cancelled",
		MsgEvalRescheduledTitle:      "Evaluation moved",
		MsgEvalRescheduledBody:       "{project} moved: {prev} → {when}",
		MsgEvalReminderTitle:         "Evaluation in {lead}",
		MsgEvalReminderCorrectorBody: "{when} · {project} — you evaluate {who}",
		MsgEvalReminderCorrectedBody: "{when} · {project} — evaluator: {who}",
		MsgSlotReminderTitle:         "Your open slot starts in {lead}",
		MsgSlotReminderBody:          "You have a slot open for {span} from {when}. If you can't be at the cluster, close it now.",
		MsgConflictTitle:             "Schedule conflict",
		MsgConflictEvalBody:          "{when} {project} overlaps: {titles}",
		MsgConflictWindowBody:        "Your open slot at {when} overlaps: {titles}",
		MsgDailyDigestTitle:          "Today",
		MsgDailyDigestSummary:        "Evaluations: {evals} · Open slots: {windows}",
		MsgDailyDigestEvalLine:       "{clock} {project} ({role})",
		MsgDailyDigestWindowLine:     "{clock} open slot ({span})",
		MsgIntraTokenInvalidTitle:    "42 login needed",
		MsgIntraTokenInvalidBody:     "The connection to the 42 intra was lost. Open the app and log in again.",
		MsgRoleCorrector:             "evaluator",
		MsgRoleCorrected:             "evaluated",
		MsgWhoHidden:                 "hidden",
		MsgProjectUnknown:            "evaluation",
		MsgExamReminderTitle:         "Exam in {lead}",
		MsgExamReminderBody:          "{when} · {name} · {where}",
		MsgExamConflictBody:          "{when} {name} overlaps: {titles}",
		MsgExamSlotOpenTitle:         "Open slot during your exam",
		MsgExamSlotOpenBody:          "You have a slot open during {name} at {when} ({span} from {wstart}). Close it now, or you will have to cancel the evaluation.",
		MsgDailyDigestExamLine:       "{clock} {name} (exam)",
		MsgWhereUnknown:              "location to be announced",
		MsgICSCalendarName:           "Telecadeta",
		MsgICSEvalSummary:            "{project} · {role}",
		MsgICSCancelled:              "cancelled",
		MsgICSEvalCorrector:          "You evaluate {who}",
		MsgICSEvalCorrected:          "Evaluator: {who}",
		MsgICSEvalTeam:               "Team: {team}",
		MsgICSEvalMark:               "Result: {mark}",
		MsgICSWindowSummary:          "Open slot ({span})",
		MsgICSConflicts:              "Overlaps: {titles}",
	},
	"fr": {
		MsgEvalCreatedCorrectorTitle: "Évaluation réservée",
		MsgEvalCreatedCorrectorBody:  "{when} · {project} — vous évaluez {who}",
		MsgEvalCreatedCorrectedTitle: "Évaluation planifiée",
		MsgEvalCreatedCorrectedBody:  "{when} · {project} — évaluateur : {who}",
		MsgEvalCancelledTitle:        "Évaluation annulée",
		MsgEvalCancelledBody:         "{when} · {project} a été annulée",
		MsgEvalRescheduledTitle:      "Évaluation déplacée",
		MsgEvalRescheduledBody:       "{project} déplacée : {prev} → {when}",
		MsgEvalReminderTitle:         "Évaluation dans {lead}",
		MsgEvalReminderCorrectorBody: "{when} · {project} — vous évaluez {who}",
		MsgEvalReminderCorrectedBody: "{when} · {project} — évaluateur : {who}",
		MsgSlotReminderTitle:         "Créneau ouvert dans {lead}",
		MsgSlotReminderBody:          "Vous avez un créneau ouvert {when}, pendant {span}. Si vous ne pouvez pas être au cluster, fermez-le maintenant.",
		MsgConflictTitle:             "Conflit d'horaire",
		MsgConflictEvalBody:          "{when} {project} chevauche : {titles}",
		MsgConflictWindowBody:        "Votre créneau ouvert à {when} chevauche : {titles}",
		MsgDailyDigestTitle:          "Aujourd'hui",
		MsgDailyDigestSummary:        "Évaluations : {evals} · Créneaux ouverts : {windows}",
		MsgDailyDigestEvalLine:       "{clock} {project} ({role})",
		MsgDailyDigestWindowLine:     "{clock} créneau ouvert ({span})",
		MsgIntraTokenInvalidTitle:    "Connexion 42 requise",
		MsgIntraTokenInvalidBody:     "La connexion à l'intra 42 a été perdue. Ouvrez l'application et reconnectez-vous.",
		MsgRoleCorrector:             "évaluateur",
		MsgRoleCorrected:             "évalué",
		MsgWhoHidden:                 "masqué",
		MsgProjectUnknown:            "évaluation",
		MsgExamReminderTitle:         "Examen dans {lead}",
		MsgExamReminderBody:          "{when} · {name} · {where}",
		MsgExamConflictBody:          "{when} {name} chevauche : {titles}",
		MsgExamSlotOpenTitle:         "Créneau ouvert pendant votre examen",
		MsgExamSlotOpenBody:          "Vous avez un créneau ouvert pendant {name} {when} ({span} à partir de {wstart}). Fermez-le maintenant, sinon vous devrez annuler l'évaluation.",
		MsgDailyDigestExamLine:       "{clock} {name} (examen)",
		MsgWhereUnknown:              "lieu à préciser",
		MsgICSCalendarName:           "Telecadeta",
		MsgICSEvalSummary:            "{project} · {role}",
		MsgICSCancelled:              "annulée",
		MsgICSEvalCorrector:          "Vous évaluez {who}",
		MsgICSEvalCorrected:          "Évaluateur : {who}",
		MsgICSEvalTeam:               "Équipe : {team}",
		MsgICSEvalMark:               "Résultat : {mark}",
		MsgICSWindowSummary:          "Créneau ouvert ({span})",
		MsgICSConflicts:              "Chevauche : {titles}",
	},
	"pt": {
		MsgEvalCreatedCorrectorTitle: "Avaliação marcada",
		MsgEvalCreatedCorrectorBody:  "{when} · {project} — você avalia {who}",
		MsgEvalCreatedCorrectedTitle: "Avaliação agendada",
		MsgEvalCreatedCorrectedBody:  "{when} · {project} — avaliador: {who}",
		MsgEvalCancelledTitle:        "Avaliação cancelada",
		MsgEvalCancelledBody:         "{when} · {project} foi cancelada",
		MsgEvalRescheduledTitle:      "Avaliação remarcada",
		MsgEvalRescheduledBody:       "{project} remarcada: {prev} → {when}",
		MsgEvalReminderTitle:         "Avaliação em {lead}",
		MsgEvalReminderCorrectorBody: "{when} · {project} — você avalia {who}",
		MsgEvalReminderCorrectedBody: "{when} · {project} — avaliador: {who}",
		MsgSlotReminderTitle:         "Slot aberto em {lead}",
		MsgSlotReminderBody:          "Você tem um slot aberto por {span} a partir de {when}. Se não puder estar no cluster, feche-o agora.",
		MsgConflictTitle:             "Conflito de horário",
		MsgConflictEvalBody:          "{when} {project} coincide com: {titles}",
		MsgConflictWindowBody:        "Seu slot aberto às {when} coincide com: {titles}",
		MsgDailyDigestTitle:          "Hoje",
		MsgDailyDigestSummary:        "Avaliações: {evals} · Slots abertos: {windows}",
		MsgDailyDigestEvalLine:       "{clock} {project} ({role})",
		MsgDailyDigestWindowLine:     "{clock} slot aberto ({span})",
		MsgIntraTokenInvalidTitle:    "Login na 42 necessário",
		MsgIntraTokenInvalidBody:     "A conexão com a intra da 42 foi perdida. Abra o app e faça login novamente.",
		MsgRoleCorrector:             "avaliador",
		MsgRoleCorrected:             "avaliado",
		MsgWhoHidden:                 "oculto",
		MsgProjectUnknown:            "avaliação",
		MsgExamReminderTitle:         "Prova em {lead}",
		MsgExamReminderBody:          "{when} · {name} · {where}",
		MsgExamConflictBody:          "{when} {name} coincide com: {titles}",
		MsgExamSlotOpenTitle:         "Slot aberto durante sua prova",
		MsgExamSlotOpenBody:          "Você tem um slot aberto durante {name} {when} ({span} a partir de {wstart}). Feche-o agora, ou terá de cancelar a avaliação.",
		MsgDailyDigestExamLine:       "{clock} {name} (prova)",
		MsgWhereUnknown:              "local a confirmar",
		MsgICSCalendarName:           "Telecadeta",
		MsgICSEvalSummary:            "{project} · {role}",
		MsgICSCancelled:              "cancelada",
		MsgICSEvalCorrector:          "Você avalia {who}",
		MsgICSEvalCorrected:          "Avaliador: {who}",
		MsgICSEvalTeam:               "Equipe: {team}",
		MsgICSEvalMark:               "Resultado: {mark}",
		MsgICSWindowSummary:          "Slot aberto ({span})",
		MsgICSConflicts:              "Coincide com: {titles}",
	},
}

// Args are the placeholder values for one message.
type Args map[string]string

// T renders key for locale, substituting {name} placeholders from args. An
// unsupported locale falls back to Default; an unknown key renders as the key
// itself so a mistake is visible rather than silent.
func T(locale, key string, args Args) string {
	msgs, ok := catalog[locale]
	if !ok {
		msgs = catalog[Default]
	}
	tmpl, ok := msgs[key]
	if !ok {
		return key
	}
	if len(args) == 0 {
		return tmpl
	}
	pairs := make([]string, 0, 2*len(args))
	for k, v := range args {
		pairs = append(pairs, "{"+k+"}", v)
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

// Keys lists every message key (for completeness tests).
func Keys() []string {
	out := make([]string, 0, len(catalog[Default]))
	for k := range catalog[Default] {
		out = append(out, k)
	}
	return out
}
