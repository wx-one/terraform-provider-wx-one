# A security group can be imported by specifying the id and projectId. Its rules can not be read back, the next apply replaces them with the configured ones.
terraform import wxone_securityGroup.example 6782c04d-62d0-4273-a523-7b3d33e60643:c935bdbd-b6d3-4617-aa62-05be1aa6b4a6
