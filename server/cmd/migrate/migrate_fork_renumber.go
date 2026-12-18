package main

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// forkMigrationRenames is the fork's migration renumbering made durable, one
// generation per upstream sync, each with its order and SQL content untouched:
//
//   - v0.8.1 put upstream on 595–616, so the fork's 595–614 moved to 617–636.
//   - v0.8.2 put upstream on 617–636, so the fork's 617–640 moved to 637–660.
//   - v0.9.0 put upstream on 637–656, so the fork's 637–667 moved to 658–687.
//   - v0.11.1 put upstream on 657–696, so the fork's 658–696 moved to 697–734
//     (the fork never spent 694).
//   - v0.14.0 put upstream on 697–762, so the fork's 697–766 moved to 763–831;
//     v0.14.1 then spent 763–778, so the fork's 763–832 moved to 779–848.
//   - M-712 landed 833 after that layout and collided with the renumbered
//     range, so it moved to 849.
//   - v0.15.0 spent 779–813, colliding with the fork's renumbered 779–848
//     range (and the fork kept adding 849–864 after v0.14.1), so the fork's
//     779–864 moved to 865–950 with internal order preserved.
//
// The generations chain: a lane that never took v0.8.1 still records 595-stems
// and lands on 697 directly, while a lane already on 658-stems (lane z) makes
// the last hop only.
//
// A lane database that ran the old numbers already has the objects and, under
// the old stems, the schema_migrations rows. Leaving those rows alone would
// make every renumbered version look unapplied and re-run its SQL — and several
// of these migrations are CREATE without IF NOT EXISTS (659_agent_question_card
// dies on `relation "agent_question_card" already exists`), which aborts the
// whole run before the server starts. So the rows are renamed in place before
// the apply loop looks at anything. A fresh database has none of the old stems,
// so the rename is a no-op there and every migration applies normally.
//
// Keeping this as data rather than 20 hand-written statements lets
// TestForkMigrationRenamesMatchFiles check each pair against the files on disk:
// a typo in a stem here would otherwise be invisible, because a rename that
// matches no row is a silent no-op.
// Each entry maps a stem some lane may still record straight to that
// migration's newest stem: a generation that has been superseded collapses into
// the newer one, which is why 595, 617, 637 and 658 all point at 697. Two entries
// sharing a target is correct, not a duplicate.
//
// This ledger is frozen: it exists only so a database that recorded an old stem
// can still upgrade. Upstream and fork files now live in separate directories
// (server/migrations/ and server/migrations/fork/), so fork numbers no longer
// collide with upstream numbers. Do not add another generation here: new fork
// migrations continue sequentially (952_* and up) inside server/migrations/fork/.
var forkMigrationRenames = [][2]string{
	{"595_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"596_agent_question_card", "866_agent_question_card"},
	{"597_agent_plan", "867_agent_plan"},
	{"598_agent_plan_review", "868_agent_plan_review"},
	{"599_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"600_project_settings", "870_project_settings"},
	{"601_workspace_account", "871_workspace_account"},
	{"602_task_supplement_mode", "872_task_supplement_mode"},
	{"603_workspace_account_managed", "873_workspace_account_managed"},
	{"604_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"605_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"606_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"607_native_question_answer", "877_native_question_answer"},
	{"608_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"609_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"610_issue_decision_response", "880_issue_decision_response"},
	{"611_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"612_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"613_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"614_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"617_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"618_agent_question_card", "866_agent_question_card"},
	{"619_agent_plan", "867_agent_plan"},
	{"620_agent_plan_review", "868_agent_plan_review"},
	{"621_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"622_project_settings", "870_project_settings"},
	{"623_workspace_account", "871_workspace_account"},
	{"624_task_supplement_mode", "872_task_supplement_mode"},
	{"625_workspace_account_managed", "873_workspace_account_managed"},
	{"626_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"627_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"628_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"629_native_question_answer", "877_native_question_answer"},
	{"630_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"631_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"632_issue_decision_response", "880_issue_decision_response"},
	{"633_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"634_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"635_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"636_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"637_agent_plan_review_threads", "885_agent_plan_review_threads"},
	{"638_issue_workflow_continue_unfinished", "886_issue_workflow_continue_unfinished"},
	{"640_agent_question_card_trigger_comment", "887_agent_question_card_trigger_comment"},
	{"637_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"638_agent_question_card", "866_agent_question_card"},
	{"639_agent_plan", "867_agent_plan"},
	{"640_agent_plan_review", "868_agent_plan_review"},
	{"641_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"642_project_settings", "870_project_settings"},
	{"643_workspace_account", "871_workspace_account"},
	{"644_task_supplement_mode", "872_task_supplement_mode"},
	{"645_workspace_account_managed", "873_workspace_account_managed"},
	{"646_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"647_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"648_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"649_native_question_answer", "877_native_question_answer"},
	{"650_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"651_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"652_issue_decision_response", "880_issue_decision_response"},
	{"653_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"654_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"655_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"656_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"657_agent_plan_review_threads", "885_agent_plan_review_threads"},
	{"658_issue_workflow_continue_unfinished", "886_issue_workflow_continue_unfinished"},
	{"660_agent_question_card_trigger_comment", "887_agent_question_card_trigger_comment"},
	{"661_question", "888_question"},
	{"662_question_group_index", "889_question_group_index"},
	{"663_question_task_status_index", "890_question_task_status_index"},
	{"664_question_issue_status_index", "891_question_issue_status_index"},
	{"665_ask_plan_escalation_ladder", "892_ask_plan_escalation_ladder"},
	{"666_plan_comment_revision", "893_plan_comment_revision"},
	{"667_ask_plan_reminder", "894_ask_plan_reminder"},
	{"658_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"659_agent_question_card", "866_agent_question_card"},
	{"660_agent_plan", "867_agent_plan"},
	{"661_agent_plan_review", "868_agent_plan_review"},
	{"662_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"663_project_settings", "870_project_settings"},
	{"664_workspace_account", "871_workspace_account"},
	{"665_task_supplement_mode", "872_task_supplement_mode"},
	{"666_workspace_account_managed", "873_workspace_account_managed"},
	{"667_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"668_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"669_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"670_native_question_answer", "877_native_question_answer"},
	{"671_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"672_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"673_issue_decision_response", "880_issue_decision_response"},
	{"674_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"675_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"676_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"677_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"678_agent_plan_review_threads", "885_agent_plan_review_threads"},
	{"679_issue_workflow_continue_unfinished", "886_issue_workflow_continue_unfinished"},
	{"680_agent_question_card_trigger_comment", "887_agent_question_card_trigger_comment"},
	{"681_question", "888_question"},
	{"682_question_group_index", "889_question_group_index"},
	{"683_question_task_status_index", "890_question_task_status_index"},
	{"684_question_issue_status_index", "891_question_issue_status_index"},
	{"685_ask_plan_escalation_ladder", "892_ask_plan_escalation_ladder"},
	{"686_plan_comment_revision", "893_plan_comment_revision"},
	{"687_ask_plan_reminder", "894_ask_plan_reminder"},
	{"688_runtime_profile_fork_union", "895_runtime_profile_fork_union"},
	{"689_model_tier", "896_model_tier"},
	{"690_model_tier_index", "897_model_tier_index"},
	{"691_agent_use_tiers", "898_agent_use_tiers"},
	{"692_model_tier_cooldown", "899_model_tier_cooldown"},
	{"693_task_tier_explicit", "900_task_tier_explicit"},
	{"695_agent_task_pending_tier_unique", "901_agent_task_pending_tier_unique"},
	{"696_drop_pending_issue_agent_thread_v3", "902_drop_pending_issue_agent_thread_v3"},
	{"697_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"698_agent_question_card", "866_agent_question_card"},
	{"699_agent_plan", "867_agent_plan"},
	{"700_agent_plan_review", "868_agent_plan_review"},
	{"701_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"702_project_settings", "870_project_settings"},
	{"703_workspace_account", "871_workspace_account"},
	{"704_task_supplement_mode", "872_task_supplement_mode"},
	{"705_workspace_account_managed", "873_workspace_account_managed"},
	{"706_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"707_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"708_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"709_native_question_answer", "877_native_question_answer"},
	{"710_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"711_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"712_issue_decision_response", "880_issue_decision_response"},
	{"713_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"714_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"715_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"716_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"717_agent_plan_review_threads", "885_agent_plan_review_threads"},
	{"718_issue_workflow_continue_unfinished", "886_issue_workflow_continue_unfinished"},
	{"719_agent_question_card_trigger_comment", "887_agent_question_card_trigger_comment"},
	{"720_question", "888_question"},
	{"721_question_group_index", "889_question_group_index"},
	{"722_question_task_status_index", "890_question_task_status_index"},
	{"723_question_issue_status_index", "891_question_issue_status_index"},
	{"724_ask_plan_escalation_ladder", "892_ask_plan_escalation_ladder"},
	{"725_plan_comment_revision", "893_plan_comment_revision"},
	{"726_ask_plan_reminder", "894_ask_plan_reminder"},
	{"727_runtime_profile_fork_union", "895_runtime_profile_fork_union"},
	{"728_model_tier", "896_model_tier"},
	{"729_model_tier_index", "897_model_tier_index"},
	{"730_agent_use_tiers", "898_agent_use_tiers"},
	{"731_model_tier_cooldown", "899_model_tier_cooldown"},
	{"732_task_tier_explicit", "900_task_tier_explicit"},
	{"733_agent_task_pending_tier_unique", "901_agent_task_pending_tier_unique"},
	{"734_drop_pending_issue_agent_thread_v3", "902_drop_pending_issue_agent_thread_v3"},
	{"735_model_tier_roles", "903_model_tier_roles"},
	{"736_agent_preset", "904_agent_preset"},
	{"737_agent_preset_workspace_name_index", "905_agent_preset_workspace_name_index"},
	{"738_agent_task_requested_tier_unique", "906_agent_task_requested_tier_unique"},
	{"739_drop_pending_actual_tier_unique", "907_drop_pending_actual_tier_unique"},
	{"740_model_tier_members", "908_model_tier_members"},
	{"741_model_tier_role", "909_model_tier_role"},
	{"742_model_tier_role_unique_index", "910_model_tier_role_unique_index"},
	{"743_model_tier_role_lookup_index", "911_model_tier_role_lookup_index"},
	{"744_tier_role_registry", "912_tier_role_registry"},
	{"745_tier_role_unique_index", "913_tier_role_unique_index"},
	{"746_drop_tier_role_vocabulary", "914_drop_tier_role_vocabulary"},
	{"747_agent_role_subtype", "915_agent_role_subtype"},
	{"748_agent_role_subtype_index", "916_agent_role_subtype_index"},
	{"749_agent_implements_role_index", "917_agent_implements_role_index"},
	{"751_issue_decision_record", "918_issue_decision_record"},
	{"752_issue_decision_record_comment_index", "919_issue_decision_record_comment_index"},
	{"753_issue_decision_record_issue_index", "920_issue_decision_record_issue_index"},
	{"754_issue_decision_record_supersedes_index", "921_issue_decision_record_supersedes_index"},
	{"755_issue_decision_pairs", "922_issue_decision_pairs"},
	{"756_issue_decision_comment_index_swap", "923_issue_decision_comment_index_swap"},
	{"757_issue_decision_comment_decided_index", "924_issue_decision_comment_decided_index"},
	{"758_model_tier_role_auto_pick", "925_model_tier_role_auto_pick"},
	{"759_agent_type_conversion", "926_agent_type_conversion"},
	{"760_moct_pending_notified", "927_moct_pending_notified"},
	{"761_jev_shadow_decision", "928_jev_shadow_decision"},
	{"762_jev_shadow_decision_point_created_index", "929_jev_shadow_decision_point_created_index"},
	{"763_task_memory_mark", "930_task_memory_mark"},
	{"764_task_memory_mark_workspace_index", "931_task_memory_mark_workspace_index"},
	{"765_ask_answer_wakeup_actor", "932_ask_answer_wakeup_actor"},
	{"766_agent_runtime_session_policy", "933_agent_runtime_session_policy"},
	{"763_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"764_agent_question_card", "866_agent_question_card"},
	{"765_agent_plan", "867_agent_plan"},
	{"766_agent_plan_review", "868_agent_plan_review"},
	{"767_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"768_project_settings", "870_project_settings"},
	{"769_workspace_account", "871_workspace_account"},
	{"770_task_supplement_mode", "872_task_supplement_mode"},
	{"771_workspace_account_managed", "873_workspace_account_managed"},
	{"772_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"773_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"774_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"775_native_question_answer", "877_native_question_answer"},
	{"776_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"777_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"778_issue_decision_response", "880_issue_decision_response"},
	{"779_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"780_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"781_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"782_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"783_agent_plan_review_threads", "885_agent_plan_review_threads"},
	{"784_issue_workflow_continue_unfinished", "886_issue_workflow_continue_unfinished"},
	{"785_agent_question_card_trigger_comment", "887_agent_question_card_trigger_comment"},
	{"786_question", "888_question"},
	{"787_question_group_index", "889_question_group_index"},
	{"788_question_task_status_index", "890_question_task_status_index"},
	{"789_question_issue_status_index", "891_question_issue_status_index"},
	{"790_ask_plan_escalation_ladder", "892_ask_plan_escalation_ladder"},
	{"791_plan_comment_revision", "893_plan_comment_revision"},
	{"792_ask_plan_reminder", "894_ask_plan_reminder"},
	{"793_runtime_profile_fork_union", "895_runtime_profile_fork_union"},
	{"794_model_tier", "896_model_tier"},
	{"795_model_tier_index", "897_model_tier_index"},
	{"796_agent_use_tiers", "898_agent_use_tiers"},
	{"797_model_tier_cooldown", "899_model_tier_cooldown"},
	{"798_task_tier_explicit", "900_task_tier_explicit"},
	{"799_agent_task_pending_tier_unique", "901_agent_task_pending_tier_unique"},
	{"800_drop_pending_issue_agent_thread_v3", "902_drop_pending_issue_agent_thread_v3"},
	{"801_model_tier_roles", "903_model_tier_roles"},
	{"802_agent_preset", "904_agent_preset"},
	{"803_agent_preset_workspace_name_index", "905_agent_preset_workspace_name_index"},
	{"804_agent_task_requested_tier_unique", "906_agent_task_requested_tier_unique"},
	{"805_drop_pending_actual_tier_unique", "907_drop_pending_actual_tier_unique"},
	{"806_model_tier_members", "908_model_tier_members"},
	{"807_model_tier_role", "909_model_tier_role"},
	{"808_model_tier_role_unique_index", "910_model_tier_role_unique_index"},
	{"809_model_tier_role_lookup_index", "911_model_tier_role_lookup_index"},
	{"810_tier_role_registry", "912_tier_role_registry"},
	{"811_tier_role_unique_index", "913_tier_role_unique_index"},
	{"812_drop_tier_role_vocabulary", "914_drop_tier_role_vocabulary"},
	{"813_agent_role_subtype", "915_agent_role_subtype"},
	{"814_agent_role_subtype_index", "916_agent_role_subtype_index"},
	{"815_agent_implements_role_index", "917_agent_implements_role_index"},
	{"816_issue_decision_record", "918_issue_decision_record"},
	{"817_issue_decision_record_comment_index", "919_issue_decision_record_comment_index"},
	{"818_issue_decision_record_issue_index", "920_issue_decision_record_issue_index"},
	{"819_issue_decision_record_supersedes_index", "921_issue_decision_record_supersedes_index"},
	{"820_issue_decision_pairs", "922_issue_decision_pairs"},
	{"821_issue_decision_comment_index_swap", "923_issue_decision_comment_index_swap"},
	{"822_issue_decision_comment_decided_index", "924_issue_decision_comment_decided_index"},
	{"823_model_tier_role_auto_pick", "925_model_tier_role_auto_pick"},
	{"824_agent_type_conversion", "926_agent_type_conversion"},
	{"825_moct_pending_notified", "927_moct_pending_notified"},
	{"826_jev_shadow_decision", "928_jev_shadow_decision"},
	{"827_jev_shadow_decision_point_created_index", "929_jev_shadow_decision_point_created_index"},
	{"828_task_memory_mark", "930_task_memory_mark"},
	{"829_task_memory_mark_workspace_index", "931_task_memory_mark_workspace_index"},
	{"830_ask_answer_wakeup_actor", "932_ask_answer_wakeup_actor"},
	{"831_agent_runtime_session_policy", "933_agent_runtime_session_policy"},
	{"832_ask_timeout_policy", "934_ask_timeout_policy"},
	// M-712 landed its migration after the v0.14.1 renumbering was laid out and
	// took 833, which the renumbered fork range already uses.
	{"833_agent_trusted_automation", "935_agent_trusted_automation"},
	// v0.15.0 spent 779–813, colliding with the fork's renumbered 779–848
	// range (and the fork kept adding 849–864 after v0.14.1), so the fork's
	// 779–864 moved to 865–950 with internal order preserved.
	{"779_runtime_profile_add_freebuff", "865_runtime_profile_add_freebuff"},
	{"780_agent_question_card", "866_agent_question_card"},
	{"781_agent_plan", "867_agent_plan"},
	{"782_agent_plan_review", "868_agent_plan_review"},
	{"783_agent_task_queue_blocked", "869_agent_task_queue_blocked"},
	{"784_project_settings", "870_project_settings"},
	{"785_workspace_account", "871_workspace_account"},
	{"786_task_supplement_mode", "872_task_supplement_mode"},
	{"787_workspace_account_managed", "873_workspace_account_managed"},
	{"788_workspace_account_runtime_index", "874_workspace_account_runtime_index"},
	{"789_workspace_account_daemon_id_index", "875_workspace_account_daemon_id_index"},
	{"790_decision_delivered_supplement_index", "876_decision_delivered_supplement_index"},
	{"791_native_question_answer", "877_native_question_answer"},
	{"792_native_question_answer_seq_index", "878_native_question_answer_seq_index"},
	{"793_native_question_answer_request_index", "879_native_question_answer_request_index"},
	{"794_issue_decision_response", "880_issue_decision_response"},
	{"795_issue_decision_response_request_index", "881_issue_decision_response_request_index"},
	{"796_issue_decision_response_id_index", "882_issue_decision_response_id_index"},
	{"797_decision_handoff_wakeup", "883_decision_handoff_wakeup"},
	{"798_workspace_account_engine_version", "884_workspace_account_engine_version"},
	{"799_agent_plan_review_threads", "885_agent_plan_review_threads"},
	{"800_issue_workflow_continue_unfinished", "886_issue_workflow_continue_unfinished"},
	{"801_agent_question_card_trigger_comment", "887_agent_question_card_trigger_comment"},
	{"802_question", "888_question"},
	{"803_question_group_index", "889_question_group_index"},
	{"804_question_task_status_index", "890_question_task_status_index"},
	{"805_question_issue_status_index", "891_question_issue_status_index"},
	{"806_ask_plan_escalation_ladder", "892_ask_plan_escalation_ladder"},
	{"807_plan_comment_revision", "893_plan_comment_revision"},
	{"808_ask_plan_reminder", "894_ask_plan_reminder"},
	{"809_runtime_profile_fork_union", "895_runtime_profile_fork_union"},
	{"810_model_tier", "896_model_tier"},
	{"811_model_tier_index", "897_model_tier_index"},
	{"812_agent_use_tiers", "898_agent_use_tiers"},
	{"813_model_tier_cooldown", "899_model_tier_cooldown"},
	{"814_task_tier_explicit", "900_task_tier_explicit"},
	{"815_agent_task_pending_tier_unique", "901_agent_task_pending_tier_unique"},
	{"816_drop_pending_issue_agent_thread_v3", "902_drop_pending_issue_agent_thread_v3"},
	{"817_model_tier_roles", "903_model_tier_roles"},
	{"818_agent_preset", "904_agent_preset"},
	{"819_agent_preset_workspace_name_index", "905_agent_preset_workspace_name_index"},
	{"820_agent_task_requested_tier_unique", "906_agent_task_requested_tier_unique"},
	{"821_drop_pending_actual_tier_unique", "907_drop_pending_actual_tier_unique"},
	{"822_model_tier_members", "908_model_tier_members"},
	{"823_model_tier_role", "909_model_tier_role"},
	{"824_model_tier_role_unique_index", "910_model_tier_role_unique_index"},
	{"825_model_tier_role_lookup_index", "911_model_tier_role_lookup_index"},
	{"826_tier_role_registry", "912_tier_role_registry"},
	{"827_tier_role_unique_index", "913_tier_role_unique_index"},
	{"828_drop_tier_role_vocabulary", "914_drop_tier_role_vocabulary"},
	{"829_agent_role_subtype", "915_agent_role_subtype"},
	{"830_agent_role_subtype_index", "916_agent_role_subtype_index"},
	{"831_agent_implements_role_index", "917_agent_implements_role_index"},
	{"832_issue_decision_record", "918_issue_decision_record"},
	{"833_issue_decision_record_comment_index", "919_issue_decision_record_comment_index"},
	{"834_issue_decision_record_issue_index", "920_issue_decision_record_issue_index"},
	{"835_issue_decision_record_supersedes_index", "921_issue_decision_record_supersedes_index"},
	{"836_issue_decision_pairs", "922_issue_decision_pairs"},
	{"837_issue_decision_comment_index_swap", "923_issue_decision_comment_index_swap"},
	{"838_issue_decision_comment_decided_index", "924_issue_decision_comment_decided_index"},
	{"839_model_tier_role_auto_pick", "925_model_tier_role_auto_pick"},
	{"840_agent_type_conversion", "926_agent_type_conversion"},
	{"841_moct_pending_notified", "927_moct_pending_notified"},
	{"842_jev_shadow_decision", "928_jev_shadow_decision"},
	{"843_jev_shadow_decision_point_created_index", "929_jev_shadow_decision_point_created_index"},
	{"844_task_memory_mark", "930_task_memory_mark"},
	{"845_task_memory_mark_workspace_index", "931_task_memory_mark_workspace_index"},
	{"846_ask_answer_wakeup_actor", "932_ask_answer_wakeup_actor"},
	{"847_agent_runtime_session_policy", "933_agent_runtime_session_policy"},
	{"848_ask_timeout_policy", "934_ask_timeout_policy"},
	{"849_agent_trusted_automation", "935_agent_trusted_automation"},
	{"850_task_step_telemetry", "936_task_step_telemetry"},
	{"851_task_step_telemetry_task_seq_index", "937_task_step_telemetry_task_seq_index"},
	{"852_feedback_report_fields", "938_feedback_report_fields"},
	{"853_model_tier_custom_args", "939_model_tier_custom_args"},
	{"854_model_tier_allow_fallback", "940_model_tier_allow_fallback"},
	{"855_model_tier_member_idle_watchdog_strikes", "941_model_tier_member_idle_watchdog_strikes"},
	{"856_agent_task_queue_tier_member_active_index", "942_agent_task_queue_tier_member_active_index"},
	{"857_session_context_cursor", "943_session_context_cursor"},
	{"858_model_tier_role_min_difficulty", "944_model_tier_role_min_difficulty"},
	{"859_agent_task_queue_tier_member_queued_index", "945_agent_task_queue_tier_member_queued_index"},
	{"860_agent_task_queue_legacy_tier_queued_index", "946_agent_task_queue_legacy_tier_queued_index"},
	{"861_agent_task_queue_runtime_queued_index", "947_agent_task_queue_runtime_queued_index"},
	{"862_difficulty_select_owner_quote", "948_difficulty_select_owner_quote"},
	{"863_model_tier_member_quota_strikes", "949_model_tier_member_quota_strikes"},
	{"864_resume_role_autopilots_runtime_required", "950_resume_role_autopilots_runtime_required"},
	// M-1007 (#601) landed the barrier migration as upstream-style 814; the
	// v0.16.1 sync spends 814 on lark_app_connection, so the fork migration
	// moved to the fork series: first as 959, then as 962 after #603 took
	// 959 for tier_cost_models when this branch merged origin/multica-moct.
	// Lanes that recorded 814_barrier_* rename in place; the 962 SQL is
	// CREATE OR REPLACE, so a re-run is safe.
	{"814_barrier_closing_statuses", "962_barrier_closing_statuses"},
}

// forkMigrationRenameOrder applies old stems in descending numeric order.
// Historical generations map directly to the newest stem for each migration.
func forkMigrationRenameOrder() [][2]string {
	ordered := make([][2]string, len(forkMigrationRenames))
	copy(ordered, forkMigrationRenames)
	sort.SliceStable(ordered, func(i, j int) bool {
		return migrationNumber(ordered[i][0]) > migrationNumber(ordered[j][0])
	})
	return ordered
}

// migrationNumber reads the leading number of a migration stem.
func migrationNumber(stem string) int {
	head, _, _ := strings.Cut(stem, "_")
	n, err := strconv.Atoi(head)
	if err != nil {
		return -1
	}
	return n
}

// renameRenumberedForkMigrations moves each pre-sync version row onto its new
// stem on the caller's pinned connection, so the apply loop sees one
// authoritative row per migration. The NOT EXISTS guard keeps a database that
// already recorded the new stem (a fresh install, or a run interrupted between
// the rename and the next start) from colliding on the primary key.
func renameRenumberedForkMigrations(ctx context.Context, conn *pgxpool.Conn, tableIdent string) error {
	for _, pair := range forkMigrationRenameOrder() {
		oldVersion, newVersion := pair[0], pair[1]
		statement := fmt.Sprintf(
			"UPDATE %s SET version = $1 WHERE version = $2 AND NOT EXISTS (SELECT 1 FROM %s WHERE version = $1)",
			tableIdent, tableIdent,
		)
		tag, err := conn.Exec(ctx, statement, newVersion, oldVersion)
		if err != nil {
			return fmt.Errorf("rename migration %q to %q: %w", oldVersion, newVersion, err)
		}
		if tag.RowsAffected() > 0 {
			fmt.Printf("  rename %s -> %s\n", oldVersion, newVersion)
		}
	}
	return nil
}
