package compliance.policy.process.ensure_arguments_not_contain_value_appropriate

import data.benchmark_data_adapter
import data.compliance.lib.common as lib_common
import data.compliance.policy.process.common as process_common
import data.compliance.policy.process.data_adapter
import future.keywords.if

process_args := benchmark_data_adapter.process_args

finding(entity, value) := result if {
	data_adapter.is_kube_apiserver

	# set result
	result := lib_common.generate_result_without_expected(
		lib_common.calculate_result(rule_evaluation(entity, value)),
		{"process_args": process_args},
	)
}

# passes when the argument is not set, since the value is then not excluded,
# unless the deprecated --admission-control replaces the defaults without the value
rule_evaluation(entity, value) if {
	not process_common.arg_values_contains(process_args, entity, value)
	not legacy_admission_control_omits(value)
} else := false

# kube-apiserver v1.37 still accepts --admission-control as an explicit list replacing the defaults.
legacy_admission_control_omits(value) if {
	process_args["--admission-control"]
	not process_common.arg_values_contains(process_args, "--admission-control", value)
}
