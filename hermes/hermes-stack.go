package hermes

import (
	"fmt"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsautoscaling"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsec2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsevents"
	"github.com/aws/aws-cdk-go/awscdk/v2/awseventstargets"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsiam"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslambda"
	"github.com/aws/aws-cdk-go/awscdk/v2/awss3"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsssm"
	"github.com/aws/constructs-go/constructs/v10"
	jsii "github.com/aws/jsii-runtime-go"
)

const (
	stackName    = "HermesStack"
	bucketPrefix = "hermes-data-"
	asgName      = "HermesStack-asg"
	ltName       = "HermesStack-lt"
)

func NewHermesStack(scope constructs.Construct, id string, props *HermesStackProps) awscdk.Stack {
	var sprops awscdk.StackProps
	if props != nil {
		sprops = props.StackProps
	}
	stack := awscdk.NewStack(scope, &id, &sprops)

	vpc := awsec2.NewVpc(stack, jsii.String("HermesVpc"), &awsec2.VpcProps{
		VpcName:     jsii.String(fmt.Sprintf("%s-vpc", stackName)),
		IpAddresses: awsec2.IpAddresses_Cidr(jsii.String("10.0.0.0/16")),
		MaxAzs:      jsii.Number(1),
		NatGateways: jsii.Number(0),
		SubnetConfiguration: &[]*awsec2.SubnetConfiguration{
			{
				Name:                jsii.String("Public"),
				SubnetType:          awsec2.SubnetType_PUBLIC,
				CidrMask:            jsii.Number(24),
				MapPublicIpOnLaunch: jsii.Bool(true),
			},
		},
	})

	sg := awsec2.NewSecurityGroup(stack, jsii.String("HermesSecurityGroup"), &awsec2.SecurityGroupProps{
		Vpc:               vpc,
		SecurityGroupName: jsii.String(fmt.Sprintf("%s-sg", stackName)),
		Description:       jsii.String("Hermes agent - SSM-only access, no inbound"),
		AllowAllOutbound:  jsii.Bool(true),
	})

	role := awsiam.NewRole(stack, jsii.String("HermesInstanceRole"), &awsiam.RoleProps{
		RoleName:  jsii.String(fmt.Sprintf("%s-instance-role", stackName)),
		AssumedBy: awsiam.NewServicePrincipal(jsii.String("ec2.amazonaws.com"), nil),
		ManagedPolicies: &[]awsiam.IManagedPolicy{
			awsiam.ManagedPolicy_FromAwsManagedPolicyName(jsii.String("AmazonSSMManagedInstanceCore")),
		},
	})

	instanceProfile := awsiam.NewInstanceProfile(stack, jsii.String("HermesInstanceProfile"), &awsiam.InstanceProfileProps{
		InstanceProfileName: jsii.String(fmt.Sprintf("%s-instance-profile", stackName)),
		Role:                role,
	})

	dataBucket := awss3.Bucket_FromBucketName(stack, jsii.String("HermesDataBucket"), jsii.String(fmt.Sprintf("%s%s", bucketPrefix, *stack.Region())))
	dataBucket.GrantReadWrite(role, nil)

	// Secrets Manager — scoped to hermes/*
	secretsPolicy := awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret"),
		Resources: jsii.Strings(fmt.Sprintf("arn:aws:secretsmanager:%s:%s:secret:hermes/*", *stack.Region(), *stack.Account())),
	})
	role.AddToPolicy(secretsPolicy)

	// CloudWatch Logs
	logsPolicy := awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("logs:CreateLogGroup", "logs:CreateLogStream", "logs:PutLogEvents", "logs:DescribeLogGroups", "logs:DescribeLogStreams"),
		Resources: jsii.Strings("*"),
	})
	role.AddToPolicy(logsPolicy)

	// SSM Parameter Store — scoped to parameter/*
	ssmPolicy := awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("ssm:GetParameter", "ssm:GetParameters"),
		Resources: jsii.Strings(fmt.Sprintf("arn:aws:ssm:%s:%s:parameter/*", *stack.Region(), *stack.Account())),
	})
	role.AddToPolicy(ssmPolicy)

	// EC2 read-only (volume lookup, describe instances for connect)
	ec2ReadPolicy := awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("ec2:Describe*", "ec2:List*"),
		Resources: jsii.Strings("*"),
	})
	role.AddToPolicy(ec2ReadPolicy)

	// EC2 volume attachment (for userdata to attach the data volume)
	ec2VolumePolicy := awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("ec2:AttachVolume", "ec2:CreateTags"),
		Resources: jsii.Strings("*"),
	})
	role.AddToPolicy(ec2VolumePolicy)

	subnet := (*vpc.PublicSubnets())[0]

	dataVolume := awsec2.NewVolume(stack, jsii.String("HermesDataVolume"), &awsec2.VolumeProps{
		VolumeName:       jsii.String(fmt.Sprintf("%s-data", stackName)),
		AvailabilityZone: subnet.AvailabilityZone(),
		Size:             awscdk.Size_Gibibytes(jsii.Number(50)),
		VolumeType:       awsec2.EbsDeviceVolumeType_GP3,
		Encrypted:        jsii.Bool(true),
		RemovalPolicy:    awscdk.RemovalPolicy_RETAIN,
	})

	awscdk.Tags_Of(dataVolume).Add(jsii.String("Purpose"), jsii.String("hermes-data"), nil)
	awscdk.Tags_Of(dataVolume).Add(jsii.String("Project"), jsii.String("hermes"), nil)

	// SSM parameter — migration bridge for existing volumes created before tagging existed.
	// On first deploy, userdata falls back to this if volume isn't tagged yet, then tags the volume.
	awsssm.NewStringParameter(stack, jsii.String("HermesDataVolumeId"), &awsssm.StringParameterProps{
		ParameterName: jsii.String("/hermes/data-volume-id"),
		StringValue:   dataVolume.VolumeId(),
		Description:   jsii.String("Hermes persistent data volume ID (migration bridge)"),
	})

	lt := awsec2.NewCfnLaunchTemplate(stack, jsii.String("HermesLaunchTemplate"), &awsec2.CfnLaunchTemplateProps{
		LaunchTemplateName: jsii.String(ltName),
		LaunchTemplateData: &awsec2.CfnLaunchTemplate_LaunchTemplateDataProperty{
			ImageId:      jsii.String("{{resolve:ssm:/aws/service/ami-amazon-linux-latest/al2023-ami-minimal-kernel-default-arm64}}"),
			InstanceType: jsii.String("t4g.small"),
			IamInstanceProfile: &awsec2.CfnLaunchTemplate_IamInstanceProfileProperty{
				Name: instanceProfile.InstanceProfileName(),
			},
			NetworkInterfaces: &[]*awsec2.CfnLaunchTemplate_NetworkInterfaceProperty{
				{
					AssociatePublicIpAddress: jsii.Bool(true),
					DeviceIndex:              jsii.Number(0),
					SubnetId:                 (*vpc.PublicSubnets())[0].SubnetId(),
					Groups:                   jsii.Strings(*sg.SecurityGroupId()),
				},
			},
			UserData: jsii.String(base64UserData(buildUserDataScript(*stack.Region()))),
			BlockDeviceMappings: &[]*awsec2.CfnLaunchTemplate_BlockDeviceMappingProperty{
				{
					DeviceName: jsii.String("/dev/xvda"),
					Ebs: &awsec2.CfnLaunchTemplate_EbsProperty{
						VolumeSize:          jsii.Number(20),
						VolumeType:          jsii.String("gp3"),
						DeleteOnTermination: jsii.Bool(true),
						Encrypted:           jsii.Bool(true),
					},
				},
			},
			InstanceMarketOptions: &awsec2.CfnLaunchTemplate_InstanceMarketOptionsProperty{
				MarketType: jsii.String("spot"),
				SpotOptions: &awsec2.CfnLaunchTemplate_SpotOptionsProperty{
					MaxPrice:         jsii.String("0.01"),
					SpotInstanceType: jsii.String("one-time"),
				},
			},
			MetadataOptions: &awsec2.CfnLaunchTemplate_MetadataOptionsProperty{
				HttpTokens:              jsii.String("required"),
				HttpPutResponseHopLimit: jsii.Number(2),
				HttpEndpoint:            jsii.String("enabled"),
			},
			TagSpecifications: &[]*awsec2.CfnLaunchTemplate_TagSpecificationProperty{
				{
					ResourceType: jsii.String("instance"),
					Tags: &[]*awscdk.CfnTag{
						{Key: jsii.String("Name"), Value: jsii.String(fmt.Sprintf("%s-instance", stackName))},
						{Key: jsii.String("Project"), Value: jsii.String("hermes")},
					},
				},
				{
					ResourceType: jsii.String("volume"),
					Tags: &[]*awscdk.CfnTag{
						{Key: jsii.String("Name"), Value: jsii.String(fmt.Sprintf("%s-data", stackName))},
						{Key: jsii.String("Project"), Value: jsii.String("hermes")},
					},
				},
			},
		},
	})

	asg := awsautoscaling.NewCfnAutoScalingGroup(stack, jsii.String("HermesAsg"), &awsautoscaling.CfnAutoScalingGroupProps{
		AutoScalingGroupName:             jsii.String(asgName),
		MinSize:                          jsii.String("1"),
		MaxSize:                          jsii.String("1"),
		DesiredCapacity:                  jsii.String("1"),
		NewInstancesProtectedFromScaleIn: jsii.Bool(true),
		VpcZoneIdentifier:                &[]interface{}{subnet.SubnetId()},
		LaunchTemplate: &awsautoscaling.CfnAutoScalingGroup_LaunchTemplateSpecificationProperty{
			LaunchTemplateId: lt.AttrLaunchTemplateId(),
			Version:          lt.AttrLatestVersionNumber(),
		},
		Tags: &[]*awsautoscaling.CfnAutoScalingGroup_TagPropertyProperty{
			{Key: jsii.String("Name"), Value: jsii.String(fmt.Sprintf("%s-instance", stackName)), PropagateAtLaunch: jsii.Bool(true)},
			{Key: jsii.String("Project"), Value: jsii.String("hermes"), PropagateAtLaunch: jsii.Bool(true)},
		},
	})

	asg.Node().AddDependency(lt)

	// Single toggle Lambda: handles both stop and start via EventBridge input.
	// Stop: suspend ASG processes, stop instance, instance enters stopped state (not terminated).
	// Start: start instance, resume ASG processes.
	toggleLambda := awslambda.NewFunction(stack, jsii.String("HermesToggleFunction"), &awslambda.FunctionProps{
		Runtime: awslambda.Runtime_NODEJS_20_X(),
		Handler: jsii.String("index.handler"),
		Timeout: awscdk.Duration_Seconds(jsii.Number(30)),
		Code: awslambda.Code_FromInline(jsii.String(fmt.Sprintf(`
const AWS = require('aws-sdk');
const asg = new AWS.AutoScaling();
const ec2 = new AWS.EC2();

exports.handler = async (event) => {
  const action = event?.action || 'toggle';
  console.log('Lambda invoked with action:', action);

  const asgData = await asg.describeAutoScalingGroups({
    AutoScalingGroupNames: ['%s']
  }).promise();

  const instances = asgData.AutoScalingGroups[0]?.Instances || [];
  const inServiceInstance = instances.find(i => i.LifecycleState === 'InService');
  const stoppedInstance = instances.find(i => i.LifecycleState === 'Stopped' || i.LifecycleState === 'Stopping' || i.LifecycleState === 'ShuttingDown');

  if (action === 'stop') {
    if (inServiceInstance) {
      const instanceId = inServiceInstance.InstanceId;
      console.log('Stopping instance:', instanceId);
      await asg.suspendProcesses({
        AutoScalingGroupName: '%s',
        ScalingProcesses: ['Launch', 'Terminate', 'HealthCheck', 'AZRebalance', 'ReplaceUnhealthy', 'AlarmNotification', 'ScheduledActions']
      }).promise();
      await ec2.stopInstances({ InstanceIds: [instanceId] }).promise();
      return { action: 'stop', instanceId, status: 'stopping' };
    }
    console.log('Stop requested but no InService instance found');
    return { action: 'stop', status: 'no_instance' };
  }

  if (action === 'start') {
    if (stoppedInstance) {
      const instanceId = stoppedInstance.InstanceId;
      console.log('Starting instance:', instanceId);
      await ec2.startInstances({ InstanceIds: [instanceId] }).promise();
      await asg.resumeProcesses({
        AutoScalingGroupName: '%s',
        ScalingProcesses: ['Launch', 'Terminate', 'HealthCheck', 'AZRebalance', 'ReplaceUnhealthy', 'AlarmNotification', 'ScheduledActions']
      }).promise();
      return { action: 'start', instanceId, status: 'starting' };
    }
    if (inServiceInstance) {
      console.log('Start requested but instance already InService:', inServiceInstance.InstanceId);
      return { action: 'start', instanceId: inServiceInstance.InstanceId, status: 'already_running' };
    }
    console.log('No instance found to start');
    return { action: 'start', status: 'no_instance' };
  }

  if (action === 'toggle') {
    if (inServiceInstance) {
      const instanceId = inServiceInstance.InstanceId;
      console.log('Toggling: stopping instance:', instanceId);
      await asg.suspendProcesses({
        AutoScalingGroupName: '%s',
        ScalingProcesses: ['Launch', 'Terminate', 'HealthCheck', 'AZRebalance', 'ReplaceUnhealthy', 'AlarmNotification', 'ScheduledActions']
      }).promise();
      await ec2.stopInstances({ InstanceIds: [instanceId] }).promise();
      return { action: 'stop', instanceId, status: 'stopping' };
    }
    if (stoppedInstance) {
      const instanceId = stoppedInstance.InstanceId;
      console.log('Toggling: starting instance:', instanceId);
      await ec2.startInstances({ InstanceIds: [instanceId] }).promise();
      await asg.resumeProcesses({
        AutoScalingGroupName: '%s',
        ScalingProcesses: ['Launch', 'Terminate', 'HealthCheck', 'AZRebalance', 'ReplaceUnhealthy', 'AlarmNotification', 'ScheduledActions']
      }).promise();
      return { action: 'start', instanceId, status: 'starting' };
    }
  }

  console.log('No instance found in ASG to act on');
  return { status: 'no_action' };
};
`, asgName, asgName, asgName, asgName, asgName))),
		Environment: &map[string]*string{},
	})

	toggleLambda.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("autoscaling:DescribeAutoScalingGroups", "autoscaling:SuspendProcesses", "autoscaling:ResumeProcesses"),
		Resources: jsii.Strings(fmt.Sprintf("arn:aws:autoscaling:%s:%s:autoScalingGroup:*:autoScalingGroupName/%s", *stack.Region(), *stack.Account(), asgName)),
	}))
	toggleLambda.AddToRolePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Effect:    awsiam.Effect_ALLOW,
		Actions:   jsii.Strings("ec2:StopInstances", "ec2:StartInstances", "ec2:DescribeInstances"),
		Resources: jsii.Strings("*"),
	}))

	stopRule := awsevents.NewRule(stack, jsii.String("HermesStopSchedule"), &awsevents.RuleProps{
		Description: jsii.String("Stop Hermes EC2 instance at night (20:00 UTC)"),
		Schedule: awsevents.Schedule_Cron(&awsevents.CronOptions{
			Hour:   jsii.String("20"),
			Minute: jsii.String("0"),
		}),
	})
	stopRule.AddTarget(awseventstargets.NewLambdaFunction(toggleLambda, &awseventstargets.LambdaFunctionProps{
		Event: awsevents.RuleTargetInput_FromObject(&map[string]interface{}{
			"action": "stop",
		}),
	}))

	startRule := awsevents.NewRule(stack, jsii.String("HermesStartSchedule"), &awsevents.RuleProps{
		Description: jsii.String("Start Hermes EC2 instance in the morning (05:00 UTC)"),
		Schedule: awsevents.Schedule_Cron(&awsevents.CronOptions{
			Hour:   jsii.String("5"),
			Minute: jsii.String("0"),
		}),
	})
	startRule.AddTarget(awseventstargets.NewLambdaFunction(toggleLambda, &awseventstargets.LambdaFunctionProps{
		Event: awsevents.RuleTargetInput_FromObject(&map[string]interface{}{
			"action": "start",
		}),
	}))

	awscdk.NewCfnOutput(stack, jsii.String("VpcId"), &awscdk.CfnOutputProps{
		Value:       vpc.VpcId(),
		Description: jsii.String("Hermes VPC ID"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("DataBucketName"), &awscdk.CfnOutputProps{
		Value:       dataBucket.BucketName(),
		Description: jsii.String("S3 bucket for hermes backups"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("SecurityGroupId"), &awscdk.CfnOutputProps{
		Value:       sg.SecurityGroupId(),
		Description: jsii.String("Hermes security group ID"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("InstanceRoleArn"), &awscdk.CfnOutputProps{
		Value:       role.RoleArn(),
		Description: jsii.String("IAM role attached to hermes EC2 instance"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("InstanceProfileName"), &awscdk.CfnOutputProps{
		Value:       instanceProfile.InstanceProfileName(),
		Description: jsii.String("IAM instance profile attached to hermes EC2 instance"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("DataVolumeId"), &awscdk.CfnOutputProps{
		Value:       dataVolume.VolumeId(),
		Description: jsii.String("Persistent data volume ID (RETAIN on destroy)"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("AsgName"), &awscdk.CfnOutputProps{
		Value:       jsii.String(asgName),
		Description: jsii.String("Auto Scaling Group name"),
	})
	awscdk.NewCfnOutput(stack, jsii.String("ConnectCommand"), &awscdk.CfnOutputProps{
		Value:       jsii.String(fmt.Sprintf("aws ssm start-session --target <instance-id> --region %s", *stack.Region())),
		Description: jsii.String("Use SSM Session Manager to connect to the hermes instance"),
	})

	return stack
}
