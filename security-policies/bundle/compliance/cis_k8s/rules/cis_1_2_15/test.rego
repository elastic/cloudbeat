package compliance.cis_k8s.rules.cis_1_2_15

import data.compliance.cis_k8s.data_adapter
import data.kubernetes_common.test_data
import data.lib.test
import future.keywords.if

test_violation if {
	eval_fail with input as rule_input("--disable-admission-plugins=NamespaceLifecycle")
	eval_fail with input as rule_input("--disable-admission-plugins=PodNodeSelector,NamespaceLifecycle")
	eval_fail with input as rule_input("--admission-control=NodeRestriction")
	eval_fail with input as rule_input("--admission-control=")

	# Test policy precedence even for flag combinations kube-apiserver rejects.
	eval_fail with input as rule_inputs(["--admission-control=NamespaceLifecycle", "--disable-admission-plugins=NamespaceLifecycle"])
	eval_fail with input as rule_inputs(["--admission-control=NodeRestriction", "--disable-admission-plugins=AlwaysDeny"])
}

test_pass if {
	eval_pass with input as rule_input("--disable-admission-plugins=AlwaysDeny")
	eval_pass with input as rule_input("--disable-admission-plugins=PodNodeSelector,AlwaysDeny")
	eval_pass with input as rule_input("--disable-admission-plugins=")

	# NamespaceLifecycle is enabled by default, so a missing --disable-admission-plugins passes
	eval_pass with input as rule_input("")
	eval_pass with input as rule_input("--enable-admission-plugins=NodeRestriction,NamespaceLifecycle")
	eval_pass with input as rule_input("--admission-control=NodeRestriction,NamespaceLifecycle")
	eval_pass with input as rule_inputs(["--admission-control=NamespaceLifecycle", "--disable-admission-plugins=AlwaysDeny"])
}

test_not_evaluated if {
	not_eval with input as test_data.process_input("some_process", [])
}

rule_input(argument) := rule_inputs([argument])

rule_inputs(arguments) := test_data.process_input("kube-apiserver", arguments)

eval_fail if {
	test.assert_fail(finding) with data.benchmark_data_adapter as data_adapter
}

eval_pass if {
	test.assert_pass(finding) with data.benchmark_data_adapter as data_adapter
}

not_eval if {
	not finding with data.benchmark_data_adapter as data_adapter
}
