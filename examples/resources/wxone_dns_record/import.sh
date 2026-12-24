# The records of a name and type are imported with the ID of the zone, the
# name, the type and the ID of the project
terraform import wxone_dns_record.www <zone_id>:www.example.com:A:<project_id>
